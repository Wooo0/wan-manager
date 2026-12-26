package openvpn

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	// PluginAssetName 插件发布资产名（由 .github/workflows/release.yml 交叉编译生成，与主线二进制分开分发）
	PluginAssetName = "openvpn-linux-arm64-musl.tar.gz"
	// GitHubRepo 发布仓库
	GitHubRepo = "Wooo0/wan-manager"
	// openwrtArch 下载的 OpenWrt 软件源包架构（aarch64_cortex-a53 为 armv8-a 基线，兼容 aarch64_cortex-a73_neon-vfpv4）
	openwrtArch = "aarch64_cortex-a53"
	// maxPluginDownload 插件压缩包/软件包最大下载大小
	maxPluginDownload = 64 << 20
	// maxPluginBinary 解压后 openvpn 可执行文件最大大小
	maxPluginBinary = 128 << 20
	// pluginLibLZO openvpn 运行时依赖的 LZO 共享库（OpenWrt 官方包提供）
	pluginLibLZO = "liblzo2.so.2"
)

// openwrtPackage OpenWrt 软件源中的一个软件包（sha256 取自官方 Packages 索引）。
type openwrtPackage struct {
	Feed   string // base 或 packages
	File   string // 文件名
	SHA256 string // 期望的 sha256（十六进制小写）
}

// openwrtBundle 一组可直接在 aarch64 OpenWrt（libopenssl1.1）上运行的 OpenWrt 官方包。
// 第一个包必须是 openvpn-openssl（提供 usr/sbin/openvpn），其余为运行时依赖库。
type openwrtBundle struct {
	Release  string // OpenWrt 版本，如 22.03.7
	Version  string // 展示名
	Packages []openwrtPackage
}

// openwrtBundles 按优先级排列的 OpenWrt 官方软件源包，均依赖 libopenssl1.1、liblzo2。
// 已在路由器（aarch64_cortex-a73_neon-vfpv4 / musl 1.1.24 / libopenssl 1.1.1l）实测可运行：
// 22.03.7 为 OpenVPN 2.5.8，21.02.7 为 2.5.3（musl 版本与 18.06 一致），19.07.10 为 2.4.11（兼容旧服务端）。
var openwrtBundles = []openwrtBundle{
	{
		Release: "22.03.7",
		Version: "OpenWrt 22.03.7 openvpn-openssl 2.5.8-1",
		Packages: []openwrtPackage{
			{Feed: "packages", File: "openvpn-openssl_2.5.8-1_aarch64_cortex-a53.ipk", SHA256: "809eea8a6d7eaddc741e2827d2c86fafd87b44d5d815e94087be2f0b19998c12"},
			{Feed: "packages", File: "liblzo2_2.10-4_aarch64_cortex-a53.ipk", SHA256: "fa85cdb19232a130cf469d954609120b952b135b55ac33e0d2278044224eaa5f"},
		},
	},
	{
		Release: "21.02.7",
		Version: "OpenWrt 21.02.7 openvpn-openssl 2.5.3-4",
		Packages: []openwrtPackage{
			{Feed: "packages", File: "openvpn-openssl_2.5.3-4_aarch64_cortex-a53.ipk", SHA256: "4c98b35029a4d88a64de325376be991596638cc532ab956e1df7703718c03070"},
			{Feed: "packages", File: "liblzo2_2.10-4_aarch64_cortex-a53.ipk", SHA256: "7a29d2928c71ffdaf8caa507b8185a63d06a0556b58a4256bc96321022868dde"},
		},
	},
	{
		Release: "19.07.10",
		Version: "OpenWrt 19.07.10 openvpn-openssl 2.4.11-1",
		Packages: []openwrtPackage{
			{Feed: "base", File: "openvpn-openssl_2.4.11-1_aarch64_cortex-a53.ipk", SHA256: "52bad8137bea695160a0751bc2bf95fe6871df6928fa3804693ca287268dc0bf"},
			{Feed: "base", File: "liblzo2_2.10-2_aarch64_cortex-a53.ipk", SHA256: "73672377d8f1950f13feef66211981fa12e5b26dd7730a9fc6317dcf40dec52b"},
		},
	},
}

// openwrtMirrors OpenWrt 下载站前缀（官方源 + 国内镜像）；
// 包路径为 /releases/<版本>/packages/<架构>/<feed>/<文件>。
var openwrtMirrors = []string{
	"https://downloads.openwrt.org",
	"https://mirrors.aliyun.com/openwrt",
}

type pluginURLPair struct {
	tar string
	sha string
}

// pluginURLPairs 返回按优先级排列的 GitHub Release 下载地址（直连 GitHub Release，再尝试国内加速镜像）。
// 用户可通过 [openvpn] download_url 指定自定义地址（同时尝试 <url>.sha256 校验）。
func pluginURLPairs(cfg Config) []pluginURLPair {
	if u := strings.TrimSpace(cfg.DownloadURL); u != "" {
		return []pluginURLPair{{tar: u, sha: u + ".sha256"}}
	}
	raw := "github.com/" + GitHubRepo + "/releases/latest/download/"
	var pairs []pluginURLPair
	add := func(base string) {
		pairs = append(pairs, pluginURLPair{
			tar: base + PluginAssetName,
			sha: base + PluginAssetName + ".sha256",
		})
	}
	add("https://" + raw)
	for _, mirror := range []string{"https://ghfast.top/", "https://ghproxy.net/", "https://ghproxy.com/"} {
		add(mirror + "https://" + raw)
	}
	// 兼容 scripts/install.sh 中使用的镜像拼接形式
	for _, mirror := range []string{"https://ghfast.top/", "https://ghproxy.net/", "https://ghproxy.com/"} {
		add(mirror + raw)
	}
	return pairs
}

// releaseURLPairs 返回 Release 资产下载地址（默认 pluginURLPairs；测试可替换以避免访问外网）。
var releaseURLPairs = pluginURLPairs

// defaultHTTPClient 插件下载使用的 HTTP 客户端。
func defaultHTTPClient() *http.Client {
	return &http.Client{Timeout: 5 * time.Minute}
}

// InstallPlugin 下载、校验并安装 OpenVPN 可执行文件到 cfg.BinaryPathResolved()。
// 下载顺序：
//  1. 自定义 download_url（若配置）：只使用该地址（按 Release 资产处理，需 <url>.sha256 校验）；
//  2. OpenWrt 官方软件源（及镜像）的 openvpn-openssl + liblzo2 .ipk：免自行编译，
//     解出 openvpn 到 <data_dir>/bin/openvpn，liblzo2.so.2 到 <data_dir>/lib/；
//  3. GitHub Release 的静态交叉编译插件 openvpn-linux-arm64-musl.tar.gz（回退）。
//
// 所有来源都必须通过 sha256 校验。
func InstallPlugin(ctx context.Context, cfg Config, progress func(string)) (string, error) {
	cfg.Normalize()
	dataDir := cfg.DataDirResolved()
	dst := cfg.BinaryPathResolved()
	if err := EnsureDataDir(dataDir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", fmt.Errorf("创建插件目录失败: %w", err)
	}

	client := defaultHTTPClient()
	var errs []string
	var lastErr error

	if strings.TrimSpace(cfg.DownloadURL) != "" {
		if err := installFromRelease(ctx, cfg, client, dst, progress, &errs); err != nil {
			lastErr = err
		} else {
			return dst, nil
		}
	} else {
		// 优先 OpenWrt 软件源在线安装包
		if err := installFromOpenWrt(ctx, cfg, client, progress, &errs); err != nil {
			lastErr = err
		} else {
			return dst, nil
		}
		// 软件源不可用时回退到自编译的 Release 静态资产
		if err := installFromRelease(ctx, cfg, client, dst, progress, &errs); err != nil {
			lastErr = err
		} else {
			return dst, nil
		}
	}

	if len(errs) > 0 {
		return "", fmt.Errorf("下载 OpenVPN 插件失败：%s", strings.Join(errs, "; "))
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", fmt.Errorf("没有可用的插件下载地址")
}

// installFromOpenWrt 从 OpenWrt 官方源/镜像下载 openvpn-openssl 与 liblzo2 的 .ipk，
// 校验 sha256 后解包安装。成功时写入 install.info 并返回 nil。
func installFromOpenWrt(ctx context.Context, cfg Config, client *http.Client, progress func(string), errs *[]string) error {
	dst := cfg.BinaryPathResolved()
	libDir := PluginLibDir(cfg)
	var lastErr error
	for _, b := range openwrtBundles {
		for _, mirror := range openwrtMirrors {
			if err := ctx.Err(); err != nil {
				return err
			}
			var pkgs [][]byte
			var urls []string
			ok := true
			for _, p := range b.Packages {
				url := strings.TrimRight(mirror, "/") + "/releases/" + b.Release + "/packages/" + openwrtArch + "/" + p.Feed + "/" + p.File
				if progress != nil {
					progress("下载 " + p.File + "（" + b.Version + "）")
				}
				data, err := fetchBytes(ctx, client, url, maxPluginDownload)
				if err != nil {
					*errs = append(*errs, fmt.Sprintf("%s: %v", url, err))
					lastErr = err
					ok = false
					break
				}
				got := sha256Hex(data)
				if !strings.EqualFold(got, p.SHA256) {
					*errs = append(*errs, fmt.Sprintf("%s: sha256 校验失败（期望 %s，实际 %s）", url, p.SHA256, got))
					lastErr = fmt.Errorf("sha256 mismatch: %s", url)
					ok = false
					break
				}
				urls = append(urls, url)
				pkgs = append(pkgs, data)
			}
			if !ok {
				continue
			}
			if progress != nil {
				progress("校验通过，正在解压安装（" + b.Version + "）")
			}
			if err := extractOpenWrtPackages(pkgs, dst, libDir); err != nil {
				*errs = append(*errs, fmt.Sprintf("%s 解包失败: %v", b.Version, err))
				lastErr = err
				continue
			}
			info := b.Version + "\n" + strings.Join(urls, "\n") + "\n"
			_ = os.WriteFile(filepath.Join(filepath.Dir(dst), "install.info"), []byte(info), 0o644)
			return nil
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("OpenWrt 软件源中没有可用的 OpenVPN 包")
	}
	return lastErr
}

// installFromRelease 从 GitHub Release（或自定义 download_url）下载 tar.gz 静态插件，
// 通过对应 .sha256 文件校验后解压 openvpn 可执行文件到 dst。
func installFromRelease(ctx context.Context, cfg Config, client *http.Client, dst string, progress func(string), errs *[]string) error {
	sourceLabel := "GitHub Release 静态编译版"
	if strings.TrimSpace(cfg.DownloadURL) != "" {
		sourceLabel = "自定义下载地址"
	}
	var lastErr error
	for _, pair := range releaseURLPairs(cfg) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if progress != nil {
			progress("下载 " + pair.tar)
		}
		archive, err := fetchBytes(ctx, client, pair.tar, maxPluginDownload)
		if err != nil {
			*errs = append(*errs, fmt.Sprintf("%s: %v", pair.tar, err))
			lastErr = err
			continue
		}
		shaBytes, err := fetchBytes(ctx, client, pair.sha, 4096)
		if err != nil {
			*errs = append(*errs, fmt.Sprintf("%s: 获取校验文件失败: %v", pair.sha, err))
			lastErr = err
			continue
		}
		want := parseSHA256File(string(shaBytes))
		if want == "" {
			*errs = append(*errs, fmt.Sprintf("%s: 校验文件格式无效", pair.sha))
			lastErr = fmt.Errorf("invalid sha256 file")
			continue
		}
		got := sha256Hex(archive)
		if !strings.EqualFold(got, want) {
			*errs = append(*errs, fmt.Sprintf("%s: sha256 校验失败（期望 %s，实际 %s）", pair.tar, want, got))
			lastErr = fmt.Errorf("sha256 mismatch")
			continue
		}
		if progress != nil {
			progress("校验通过，正在解压安装")
		}
		if err := extractOpenVPNBinary(archive, dst); err != nil {
			*errs = append(*errs, fmt.Sprintf("%s: 解压失败: %v", pair.tar, err))
			lastErr = err
			continue
		}
		_ = os.WriteFile(filepath.Join(filepath.Dir(dst), "install.info"), []byte(sourceLabel+"\n"+pair.tar+"\n"+got+"\n"), 0o644)
		return nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用的 Release 下载地址")
	}
	return lastErr
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fetchBytes(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "wan-manager-openvpn-plugin/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("响应超过大小限制 (%d 字节)", limit)
	}
	return data, nil
}

// parseSHA256File 解析 sha256sum 文件（格式：<64 hex>  <filename>），返回小写十六进制串。
func parseSHA256File(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	sum := strings.ToLower(fields[0])
	if len(sum) != 64 {
		return ""
	}
	for _, c := range sum {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return sum
}

// cleanTarRel 规范化 tar 条目名：统一斜杠、去掉 ./ 前缀与前导斜杠，并消除 ..（返回包内相对路径）。
func cleanTarRel(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	cleaned := path.Clean("/" + name)
	return strings.TrimPrefix(cleaned, "/")
}

func isELF(data []byte) bool {
	return len(data) >= 4 && bytes.Equal(data[:4], []byte{0x7f, 'E', 'L', 'F'})
}

// readIPKFiles 解析 OpenWrt .ipk（外层 gzip tar，内含 data.tar.gz），返回其中 usr/sbin/* 与 usr/lib/* 的文件内容。
func readIPKFiles(ipk []byte) (map[string][]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(ipk))
	if err != nil {
		return nil, fmt.Errorf("不是有效的 .ipk（gzip）: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var dataTar []byte
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取 .ipk 失败: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if path.Base(cleanTarRel(hdr.Name)) != "data.tar.gz" {
			continue
		}
		if hdr.Size <= 0 || hdr.Size > maxPluginDownload {
			return nil, fmt.Errorf("data.tar.gz 大小异常: %d", hdr.Size)
		}
		dataTar, err = io.ReadAll(io.LimitReader(tr, maxPluginDownload+1))
		if err != nil {
			return nil, fmt.Errorf("读取 data.tar.gz 失败: %w", err)
		}
		break
	}
	if len(dataTar) == 0 {
		return nil, fmt.Errorf(".ipk 中未找到 data.tar.gz")
	}
	dgz, err := gzip.NewReader(bytes.NewReader(dataTar))
	if err != nil {
		return nil, fmt.Errorf("data.tar.gz 损坏: %w", err)
	}
	defer dgz.Close()
	dtr := tar.NewReader(dgz)
	files := make(map[string][]byte)
	for {
		hdr, err := dtr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取 data.tar.gz 失败: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := cleanTarRel(hdr.Name)
		if name != "usr/sbin/openvpn" && !strings.HasPrefix(name, "usr/lib/") {
			continue
		}
		if hdr.Size <= 0 || hdr.Size > maxPluginBinary {
			return nil, fmt.Errorf("包内文件大小异常: %s (%d)", name, hdr.Size)
		}
		data, err := io.ReadAll(io.LimitReader(dtr, maxPluginBinary+1))
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败: %w", name, err)
		}
		if len(data) > maxPluginBinary {
			return nil, fmt.Errorf("包内文件过大: %s", name)
		}
		files[name] = data
	}
	return files, nil
}

// extractOpenWrtPackages 从 OpenWrt .ipk 包中提取 openvpn 可执行文件与运行时共享库。
// pkgs[0] 为 openvpn-openssl 主包（含 usr/sbin/openvpn），其余为依赖包（含 usr/lib/liblzo2.so.2.0.0）。
// openvpn 安装到 dstBin（0755），liblzo2 安装到 dstLibDir/liblzo2.so.2（0755，启动时经 LD_LIBRARY_PATH 加载）。
func extractOpenWrtPackages(pkgs [][]byte, dstBin, dstLibDir string) error {
	if len(pkgs) == 0 {
		return fmt.Errorf("缺少软件包")
	}
	mainFiles, err := readIPKFiles(pkgs[0])
	if err != nil {
		return err
	}
	bin := mainFiles["usr/sbin/openvpn"]
	if len(bin) == 0 {
		return fmt.Errorf("openvpn 软件包中未找到 usr/sbin/openvpn")
	}
	if len(bin) > maxPluginBinary {
		return fmt.Errorf("openvpn 文件过大")
	}
	if !isELF(bin) {
		return fmt.Errorf("openvpn 不是有效的 ELF 可执行文件")
	}

	var lzo []byte
	for _, pkg := range pkgs[1:] {
		files, err := readIPKFiles(pkg)
		if err != nil {
			return err
		}
		for name, data := range files {
			if !strings.HasPrefix(name, "usr/lib/") {
				continue
			}
			base := path.Base(name)
			if strings.HasPrefix(base, pluginLibLZO) && len(data) > 0 {
				lzo = data
			}
		}
	}
	if len(lzo) == 0 {
		return fmt.Errorf("依赖包中未找到 %s", pluginLibLZO)
	}

	// 先写共享库，最后写可执行文件：BinaryInstalled 为 true 时依赖已就绪。
	if err := writeFileAtomic(filepath.Join(dstLibDir, pluginLibLZO), lzo, 0o755); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", pluginLibLZO, err)
	}
	if err := writeFileAtomic(dstBin, bin, 0o755); err != nil {
		return fmt.Errorf("写入 openvpn 失败: %w", err)
	}
	return nil
}

// extractOpenVPNBinary 从 tar.gz（Release 资产）中提取名为 openvpn 的可执行文件并原子写入 dst。
// 仅接受 ELF 文件，防止误装脚本/损坏文件。
func extractOpenVPNBinary(archive []byte, dst string) error {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("不是有效的 tar.gz: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	found := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("读取压缩包失败: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := filepath.Base(strings.ReplaceAll(hdr.Name, "\\", "/"))
		if base != "openvpn" {
			continue
		}
		if hdr.Size <= 0 || hdr.Size > maxPluginBinary {
			return fmt.Errorf("openvpn 文件大小异常: %d", hdr.Size)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxPluginBinary+1))
		if err != nil {
			return err
		}
		if len(data) == 0 || len(data) > maxPluginBinary {
			return fmt.Errorf("openvpn 文件大小异常")
		}
		if !isELF(data) {
			return fmt.Errorf("openvpn 不是有效的 ELF 可执行文件")
		}
		tmp := dst + ".tmp"
		if err := os.WriteFile(tmp, data, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(tmp, 0o755); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		found = true
		break
	}
	if !found {
		return fmt.Errorf("压缩包中未找到 openvpn 可执行文件")
	}
	return nil
}

// PluginLibDir 返回插件自带共享库目录（<data_dir>/lib）。
func PluginLibDir(cfg Config) string {
	return filepath.Join(cfg.DataDirResolved(), "lib")
}

// pluginEnv 返回启动 openvpn 进程的环境变量：把插件自带库目录放到 LD_LIBRARY_PATH 首位，
// 使 OpenVPN 从 OpenWrt .ipk 解出的 liblzo2.so.2 优先于系统目录被加载。
func pluginEnv(cfg Config) []string {
	libDir := PluginLibDir(cfg)
	env := os.Environ()
	for i, kv := range env {
		if strings.HasPrefix(kv, "LD_LIBRARY_PATH=") {
			old := strings.TrimPrefix(kv, "LD_LIBRARY_PATH=")
			if old != "" {
				libDir += ":" + old
			}
			env[i] = "LD_LIBRARY_PATH=" + libDir
			return env
		}
	}
	return append(env, "LD_LIBRARY_PATH="+libDir)
}

// PluginSource 读取安装来源说明（install.info 首行，如 "OpenWrt 22.03.7 openvpn-openssl 2.5.8-1"），
// 未安装或缺失时返回空串。
func PluginSource(cfg Config) string {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(cfg.BinaryPathResolved()), "install.info"))
	if err != nil {
		return ""
	}
	s := string(b)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// BinaryInstalled 返回 openvpn 可执行文件是否已存在且非空。
func BinaryInstalled(cfg Config) bool {
	fi, err := os.Stat(cfg.BinaryPathResolved())
	return err == nil && fi.Mode().IsRegular() && fi.Size() > 0
}

package openvpn

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dummyOvpn 仅用于测试解析/脱敏/运行时配置生成，全部为占位内容，不含真实私钥。
const dummyOvpn = `client
dev tun
proto tcp
remote 203.0.113.10 8010
resolv-retry infinite
user nobody
group nobody
persist-key
persist-tun
redirect-gateway def1
route 10.0.0.0 255.0.0.0
up /tmp/evil-up.sh
daemon
log /tmp/openvpn.log
<ca>
-----BEGIN CERTIFICATE-----
DUMMY-CA-CERT
-----END CERTIFICATE-----
</ca>
<tls-auth>
-----BEGIN OpenVPN Static key V1-----
DUMMY-TLS-AUTH-SECRET
-----END OpenVPN Static key V1-----
</tls-auth>
<cert>
-----BEGIN CERTIFICATE-----
DUMMY-CLIENT-CERT
-----END CERTIFICATE-----
</cert>
<key>
-----BEGIN PRIVATE KEY-----
DUMMY-PRIVATE-KEY-MATERIAL
-----END PRIVATE KEY-----
</key>
remote-cert-tls server
verb 3
auth-user-pass
`

func TestConfigDefaultsAndNormalize(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Enabled {
		t.Fatalf("默认应为关闭")
	}
	if cfg.Mode != ModeSplit || cfg.Table != DefaultTable || cfg.LanInterface != DefaultLanInterface {
		t.Fatalf("默认值不符: %+v", cfg)
	}
	cfg.Mode = "bad"
	cfg.Table = 200
	cfg.LanInterface = "bad iface"
	cfg.Rules = []Rule{{
		Name:    " 测试 ",
		Enabled: true,
		Devices: []string{"aa-bb-cc-dd-ee-ff", "bad-mac"},
		SrcIPs:  []string{"192.168.1.5"},
		DstIPs:  []string{"10.0.0.0/8", "not-an-ip"},
		Domains: []string{" example.com ", "bad/domain"},
	}}
	cfg.Normalize()
	if cfg.Mode != ModeSplit {
		t.Errorf("非法 mode 应回退 split，得到 %s", cfg.Mode)
	}
	if cfg.Table != DefaultTable {
		t.Errorf("保留路由表应回退默认，得到 %d", cfg.Table)
	}
	if cfg.LanInterface != DefaultLanInterface {
		t.Errorf("非法 LAN 接口应回退默认，得到 %s", cfg.LanInterface)
	}
	r := cfg.Rules[0]
	if r.Name != "测试" {
		t.Errorf("规则名未 trim: %q", r.Name)
	}
	if len(r.Devices) != 1 || r.Devices[0] != "AA:BB:CC:DD:EE:FF" {
		t.Errorf("MAC 规范化失败: %v", r.Devices)
	}
	if len(r.SrcIPs) != 1 || r.SrcIPs[0] != "192.168.1.5/32" {
		t.Errorf("源 IP 规范化失败: %v", r.SrcIPs)
	}
	if len(r.DstIPs) != 1 || r.DstIPs[0] != "10.0.0.0/8" {
		t.Errorf("目标 IP 规范化失败: %v", r.DstIPs)
	}
	if len(r.Domains) != 1 || r.Domains[0] != "example.com" {
		t.Errorf("域名规范化失败: %v", r.Domains)
	}
}

func TestConfigValidate(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("默认配置应合法: %v", err)
	}
	cfg.Table = 2022
	if err := cfg.Validate(); err == nil {
		t.Errorf("ShellClash 保留表 2022 应校验失败")
	}
	cfg.Table = 102
	cfg.Rules = []Rule{{Name: "a", Devices: []string{"zz"}}}
	if err := ValidateRule(&cfg.Rules[0]); err == nil {
		t.Errorf("非法 MAC 应校验失败")
	}
	cfg.Rules = []Rule{{Name: "a"}, {Name: "a"}}
	if err := cfg.Validate(); err == nil {
		t.Errorf("重复规则名应校验失败")
	}
}

func TestParseInfoAndSanitize(t *testing.T) {
	info := ParseInfo(dummyOvpn)
	if len(info.Remotes) != 1 || info.Remotes[0].Host != "203.0.113.10" || info.Remotes[0].Port != "8010" {
		t.Fatalf("remote 解析错误: %+v", info.Remotes)
	}
	if info.Proto != "tcp" || info.Dev != "tun" {
		t.Errorf("proto/dev 解析错误: %+v", info)
	}
	if !info.HasPrivateKey || !info.HasCert || !info.HasCA || !info.HasTLSAuth {
		t.Errorf("inline 块标记错误: %+v", info)
	}
	if !info.HasUserPass || info.InlineAuth {
		t.Errorf("auth-user-pass 标记错误: %+v", info)
	}

	sanitized, tags := Sanitize(dummyOvpn)
	if strings.Contains(sanitized, "DUMMY-PRIVATE-KEY-MATERIAL") {
		t.Errorf("脱敏后仍包含私钥内容")
	}
	if strings.Contains(sanitized, "DUMMY-TLS-AUTH-SECRET") {
		t.Errorf("脱敏后仍包含 tls-auth 内容")
	}
	if !strings.Contains(sanitized, "DUMMY-CLIENT-CERT") {
		t.Errorf("脱敏不应删除公开证书")
	}
	if !strings.Contains(sanitized, "[已脱敏]") {
		t.Errorf("缺少脱敏占位")
	}
	if len(tags) != 2 {
		t.Errorf("期望脱敏 2 个标签，得到 %v", tags)
	}
}

func TestGenerateRuntimeConfig(t *testing.T) {
	out, err := GenerateRuntimeConfig(dummyOvpn, "/data/openvpn/auth.txt")
	if err != nil {
		t.Fatalf("生成运行时配置失败: %v", err)
	}
	for _, want := range []string{
		"remote 203.0.113.10 8010",
		"route-nopull",
		"dev tun",
		"script-security 0",
		"verb 3",
		"auth-user-pass /data/openvpn/auth.txt",
		"DUMMY-PRIVATE-KEY-MATERIAL", // 运行时配置必须保留 inline 私钥才能连接
		"<ca>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("运行时配置缺少 %q\n%s", want, out)
		}
	}
	for _, banned := range []string{
		"redirect-gateway", "route 10.0.0.0", "/tmp/evil-up.sh", "\ndaemon", "log /tmp/openvpn.log",
		"user nobody", "group nobody", "\nauth-user-pass\n", "verb 3\nverb 3",
	} {
		if strings.Contains(out, banned) {
			t.Errorf("运行时配置不应包含 %q\n%s", banned, out)
		}
	}
	if strings.Count(out, "auth-user-pass") != 1 {
		t.Errorf("auth-user-pass 应仅出现一次:\n%s", out)
	}
	if !strings.Contains(out, "\ndev tun\n") {
		// 原始 dev tun 被剥离后由末尾统一追加
		t.Errorf("dev 指令未统一接管:\n%s", out)
	}
}

func TestGenerateRuntimeConfigErrors(t *testing.T) {
	if _, err := GenerateRuntimeConfig("client\ndev tun\n", ""); err == nil {
		t.Errorf("缺少 remote 应报错")
	}
	if _, err := GenerateRuntimeConfig("client\ndev tap0\nremote 1.1.1.1 1194\n", ""); err == nil {
		t.Errorf("tap 设备应报错")
	}
}

func TestSaveOvpnAndAuth(t *testing.T) {
	dir := t.TempDir()
	info, err := SaveOvpn(dir, dummyOvpn)
	if err != nil {
		t.Fatalf("SaveOvpn 失败: %v", err)
	}
	if !info.HasPrivateKey {
		t.Errorf("保存后 info 应标记含私钥")
	}
	if _, err := os.Stat(OvpnPath(dir)); err != nil {
		t.Fatalf("client.ovpn 未落盘: %v", err)
	}
	if _, err := SaveOvpn(dir, "client\n"); err == nil {
		t.Errorf("缺少 remote 应拒绝保存")
	}
	if err := SaveAuth(dir, "user1", "pass1"); err != nil {
		t.Fatalf("SaveAuth 失败: %v", err)
	}
	if !HasAuth(dir) {
		t.Errorf("保存后 HasAuth 应为 true")
	}
	b, _ := os.ReadFile(AuthPath(dir))
	if string(b) != "user1\npass1\n" {
		t.Errorf("账号密码文件内容错误: %q", string(b))
	}
	if err := SaveAuth(dir, "", ""); err != nil {
		t.Fatalf("清除账号密码失败: %v", err)
	}
	if HasAuth(dir) {
		t.Errorf("清除后 HasAuth 应为 false")
	}
	if err := SaveAuth(dir, "user1", ""); err == nil {
		t.Errorf("仅填用户名应报错")
	}
}

func buildTestTarball(t *testing.T, binary []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{Name: "openvpn-linux-arm64-musl/openvpn", Mode: 0o755, Size: int64(len(binary))}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("写 tar header 失败: %v", err)
	}
	if _, err := tw.Write(binary); err != nil {
		t.Fatalf("写 tar 内容失败: %v", err)
	}
	// 附带一个无关文件，验证只提取 openvpn
	extra := []byte("readme")
	_ = tw.WriteHeader(&tar.Header{Name: "openvpn-linux-arm64-musl/README", Mode: 0o644, Size: int64(len(extra))})
	_, _ = tw.Write(extra)
	if err := tw.Close(); err != nil {
		t.Fatalf("关闭 tar 失败: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("关闭 gzip 失败: %v", err)
	}
	return buf.Bytes()
}

func TestInstallPluginFromHTTP(t *testing.T) {
	fakeELF := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("fake-openvpn-binary")...)
	archive := buildTestTarball(t, fakeELF)
	sum := sha256.Sum256(archive)
	shaText := hex.EncodeToString(sum[:]) + "  " + PluginAssetName + "\n"

	badSum := strings.Repeat("0", 64) + "  bad\n"
	serve := func(sha string) *httptest.Server {
		mux := http.NewServeMux()
		mux.HandleFunc("/pkg.tar.gz", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(archive)
		})
		mux.HandleFunc("/pkg.tar.gz.sha256", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(sha))
		})
		return httptest.NewServer(mux)
	}

	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.DataDir = dir
	cfg.DownloadURL = serve(shaText).URL + "/pkg.tar.gz"
	path, err := InstallPlugin(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("安装失败: %v", err)
	}
	if path != filepath.Join(dir, "bin", "openvpn") {
		t.Errorf("安装路径错误: %s", path)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取已安装文件失败: %v", err)
	}
	if !bytes.Equal(got, fakeELF) {
		t.Errorf("已安装二进制内容不符")
	}
	if !BinaryInstalled(cfg) {
		t.Errorf("BinaryInstalled 应为 true")
	}

	// 校验和不匹配必须拒绝安装
	dir2 := t.TempDir()
	cfg2 := DefaultConfig()
	cfg2.DataDir = dir2
	cfg2.DownloadURL = serve(badSum).URL + "/pkg.tar.gz"
	if _, err := InstallPlugin(context.Background(), cfg2, nil); err == nil {
		t.Errorf("sha256 校验失败时应返回错误")
	}
	if BinaryInstalled(cfg2) {
		t.Errorf("校验失败不应留下二进制")
	}
}

type testTarEntry struct {
	name     string
	data     []byte
	typeflag byte
	linkname string
	mode     int64
}

func makeTarGz(t *testing.T, entries []testTarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		flag := e.typeflag
		if flag == 0 {
			flag = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Name: e.name, Mode: mode, Typeflag: flag, Linkname: e.linkname}
		if flag == tar.TypeReg {
			hdr.Size = int64(len(e.data))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("写 tar header 失败: %v", err)
		}
		if flag == tar.TypeReg {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatalf("写 tar 内容失败: %v", err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("关闭 tar 失败: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("关闭 gzip 失败: %v", err)
	}
	return buf.Bytes()
}

// buildTestIPK 构造 OpenWrt .ipk（外层 gzip tar，内含 data.tar.gz 与 control.tar.gz）。
func buildTestIPK(t *testing.T, dataFiles []testTarEntry) []byte {
	t.Helper()
	dataTar := makeTarGz(t, dataFiles)
	controlTar := makeTarGz(t, []testTarEntry{{name: "./control", data: []byte("Package: test\n")}})
	return makeTarGz(t, []testTarEntry{
		{name: "./debian-binary", data: []byte("2.0\n")},
		{name: "./data.tar.gz", data: dataTar},
		{name: "./control.tar.gz", data: controlTar},
	})
}

func buildTestOpenVPNIPK(t *testing.T, bin []byte) []byte {
	t.Helper()
	return buildTestIPK(t, []testTarEntry{
		{name: "./etc/config/openvpn", data: []byte("config openvpn test\n")},
		{name: "./usr/sbin/openvpn", data: bin, mode: 0o755},
	})
}

func buildTestLZOIPK(t *testing.T, lzo []byte) []byte {
	t.Helper()
	return buildTestIPK(t, []testTarEntry{
		{name: "./usr", typeflag: tar.TypeDir, mode: 0o755},
		{name: "./usr/lib/liblzo2.so.2.0.0", data: lzo, mode: 0o755},
		{name: "./usr/lib/liblzo2.so.2", typeflag: tar.TypeSymlink, linkname: "liblzo2.so.2.0.0"},
	})
}

func TestExtractOpenWrtPackages(t *testing.T) {
	fakeELF := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("fake-openvpn-from-ipk")...)
	fakeLZO := []byte("fake-liblzo2-content")
	ovpnIPK := buildTestOpenVPNIPK(t, fakeELF)
	lzoIPK := buildTestLZOIPK(t, fakeLZO)

	dir := t.TempDir()
	dst := filepath.Join(dir, "bin", "openvpn")
	libDir := filepath.Join(dir, "lib")
	if err := extractOpenWrtPackages([][]byte{ovpnIPK, lzoIPK}, dst, libDir); err != nil {
		t.Fatalf("解包失败: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, fakeELF) {
		t.Fatalf("openvpn 二进制不符: err=%v len=%d", err, len(got))
	}
	gotLZO, err := os.ReadFile(filepath.Join(libDir, "liblzo2.so.2"))
	if err != nil || !bytes.Equal(gotLZO, fakeLZO) {
		t.Fatalf("liblzo2 未正确写入: err=%v", err)
	}

	// 缺少 liblzo2 依赖包必须失败
	dir2 := t.TempDir()
	if err := extractOpenWrtPackages([][]byte{ovpnIPK}, filepath.Join(dir2, "openvpn"), filepath.Join(dir2, "lib")); err == nil {
		t.Errorf("缺少 liblzo2 应报错")
	}
	// 非 ELF 必须拒绝
	badIPK := buildTestOpenVPNIPK(t, []byte("#!/bin/sh\necho bad\n"))
	dir3 := t.TempDir()
	if err := extractOpenWrtPackages([][]byte{badIPK, lzoIPK}, filepath.Join(dir3, "openvpn"), filepath.Join(dir3, "lib")); err == nil {
		t.Errorf("非 ELF 应报错")
	}
	if _, err := os.Stat(filepath.Join(dir3, "openvpn")); !os.IsNotExist(err) {
		t.Errorf("失败时不应留下二进制")
	}
	// 非 ipk 数据必须失败
	dir4 := t.TempDir()
	if err := extractOpenWrtPackages([][]byte{[]byte("not-a-tar")}, filepath.Join(dir4, "openvpn"), filepath.Join(dir4, "lib")); err == nil {
		t.Errorf("非法 ipk 应报错")
	}
}

func TestInstallPluginFromOpenWrt(t *testing.T) {
	fakeELF := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("fake-openvpn-openwrt")...)
	fakeLZO := []byte("fake-liblzo2-openwrt")
	ovpnIPK := buildTestOpenVPNIPK(t, fakeELF)
	lzoIPK := buildTestLZOIPK(t, fakeLZO)

	mux := http.NewServeMux()
	servePkg := func(name string, data []byte) {
		mux.HandleFunc("/releases/22.03.7/packages/"+openwrtArch+"/packages/"+name, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(data)
		})
	}
	servePkg("openvpn.ipk", ovpnIPK)
	servePkg("liblzo2.ipk", lzoIPK)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	oldBundles, oldMirrors := openwrtBundles, openwrtMirrors
	defer func() { openwrtBundles, openwrtMirrors = oldBundles, oldMirrors }()
	openwrtBundles = []openwrtBundle{{
		Release: "22.03.7",
		Version: "测试 OpenWrt 包",
		Packages: []openwrtPackage{
			{Feed: "packages", File: "openvpn.ipk", SHA256: sha256Hex(ovpnIPK)},
			{Feed: "packages", File: "liblzo2.ipk", SHA256: sha256Hex(lzoIPK)},
		},
	}}
	openwrtMirrors = []string{srv.URL}

	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.DataDir = dir
	path, err := InstallPlugin(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("从 OpenWrt 包安装失败: %v", err)
	}
	if path != filepath.Join(dir, "bin", "openvpn") {
		t.Errorf("安装路径错误: %s", path)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, fakeELF) {
		t.Errorf("已安装二进制内容不符: err=%v", err)
	}
	gotLZO, err := os.ReadFile(filepath.Join(PluginLibDir(cfg), "liblzo2.so.2"))
	if err != nil || !bytes.Equal(gotLZO, fakeLZO) {
		t.Errorf("liblzo2.so.2 未安装: err=%v", err)
	}
	if src := PluginSource(cfg); src != "测试 OpenWrt 包" {
		t.Errorf("PluginSource 应为测试 OpenWrt 包，得到 %q", src)
	}
	m := NewManager()
	if st := m.Status(cfg, 5); st.PluginSource != "测试 OpenWrt 包" || !st.Installed {
		t.Errorf("状态应包含插件来源且已安装: %+v", st)
	}
}

func TestInstallPluginOpenWrtFallbackToRelease(t *testing.T) {
	fakeELF := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("fake-openvpn-release")...)
	archive := buildTestTarball(t, fakeELF)
	shaText := sha256Hex(archive) + "  " + PluginAssetName + "\n"
	mux := http.NewServeMux()
	mux.HandleFunc("/pkg.tar.gz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(archive) })
	mux.HandleFunc("/pkg.tar.gz.sha256", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(shaText)) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// OpenWrt 源全部 404，模拟官方源/镜像不可用
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer dead.Close()

	oldBundles, oldMirrors, oldPairs := openwrtBundles, openwrtMirrors, releaseURLPairs
	defer func() {
		openwrtBundles, openwrtMirrors, releaseURLPairs = oldBundles, oldMirrors, oldPairs
	}()
	openwrtBundles = []openwrtBundle{{
		Release:  "22.03.7",
		Version:  "不可用源",
		Packages: []openwrtPackage{{Feed: "packages", File: "openvpn.ipk", SHA256: strings.Repeat("0", 64)}},
	}}
	openwrtMirrors = []string{dead.URL}
	releaseURLPairs = func(Config) []pluginURLPair {
		return []pluginURLPair{{tar: srv.URL + "/pkg.tar.gz", sha: srv.URL + "/pkg.tar.gz.sha256"}}
	}

	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.DataDir = dir
	path, err := InstallPlugin(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("回退 Release 安装失败: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, fakeELF) {
		t.Errorf("回退安装的二进制不符: err=%v", err)
	}
	if src := PluginSource(cfg); src != "GitHub Release 静态编译版" {
		t.Errorf("回退来源标记错误: %q", src)
	}
}

func TestInstallPluginOpenWrtRejectsBadSHA(t *testing.T) {
	fakeELF := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("fake-openvpn-tampered")...)
	ovpnIPK := buildTestOpenVPNIPK(t, fakeELF)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(ovpnIPK) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	oldBundles, oldMirrors, oldPairs := openwrtBundles, openwrtMirrors, releaseURLPairs
	defer func() {
		openwrtBundles, openwrtMirrors, releaseURLPairs = oldBundles, oldMirrors, oldPairs
	}()
	openwrtBundles = []openwrtBundle{{
		Release:  "22.03.7",
		Version:  "校验失败源",
		Packages: []openwrtPackage{{Feed: "packages", File: "openvpn.ipk", SHA256: strings.Repeat("1", 64)}},
	}}
	openwrtMirrors = []string{srv.URL}
	releaseURLPairs = func(Config) []pluginURLPair { return nil }

	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.DataDir = dir
	if _, err := InstallPlugin(context.Background(), cfg, nil); err == nil {
		t.Fatalf("sha256 不匹配应失败")
	}
	if BinaryInstalled(cfg) {
		t.Errorf("校验失败不应留下二进制")
	}
}

func TestPluginEnvAndURLLists(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataDir = t.TempDir()
	t.Setenv("LD_LIBRARY_PATH", "/old/lib")
	env := pluginEnv(cfg)
	want := "LD_LIBRARY_PATH=" + PluginLibDir(cfg) + ":/old/lib"
	found := false
	for _, kv := range env {
		if kv == want {
			found = true
		}
	}
	if !found {
		t.Errorf("LD_LIBRARY_PATH 未正确前置: want %q", want)
	}
	if len(openwrtMirrors) == 0 || len(openwrtBundles) == 0 {
		t.Errorf("OpenWrt 软件源配置为空")
	}
	for _, b := range openwrtBundles {
		if len(b.Packages) < 2 {
			t.Errorf("软件源包应包含 openvpn 与依赖库: %+v", b)
		}
		for _, p := range b.Packages {
			if len(p.SHA256) != 64 {
				t.Errorf("包 %s 缺少合法 sha256", p.File)
			}
		}
	}
	for _, m := range openwrtMirrors {
		if !strings.HasPrefix(m, "https://") {
			t.Errorf("镜像地址应为 HTTPS: %s", m)
		}
	}
}

func TestPluginURLPairs(t *testing.T) {
	cfg := DefaultConfig()
	pairs := pluginURLPairs(cfg)
	if len(pairs) == 0 {
		t.Fatalf("默认下载地址为空")
	}
	if !strings.HasPrefix(pairs[0].tar, "https://github.com/") || !strings.HasSuffix(pairs[0].tar, "/"+PluginAssetName) {
		t.Errorf("首个地址应为 GitHub Release 直连: %s", pairs[0].tar)
	}
	if pairs[0].sha != pairs[0].tar+".sha256" {
		t.Errorf("校验文件地址不匹配: %s", pairs[0].sha)
	}
	if len(pairs) < 2 {
		t.Errorf("应包含镜像回退地址")
	}
	cfg.DownloadURL = "https://example.com/custom.tar.gz"
	custom := pluginURLPairs(cfg)
	if len(custom) != 1 || custom[0].tar != cfg.DownloadURL {
		t.Errorf("自定义地址未生效: %+v", custom)
	}
}

func TestManagerApplyStates(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.DataDir = dir
	m := NewManager()

	// 关闭状态：Apply 成功且未运行
	if err := m.Apply(cfg); err != nil {
		t.Fatalf("关闭状态 Apply 应成功: %v", err)
	}
	st := m.Status(cfg, 10)
	if st.Enabled || st.Running {
		t.Errorf("关闭状态不应运行: %+v", st)
	}

	// 启用但未安装插件：返回明确错误
	cfg.Enabled = true
	if err := m.Apply(cfg); err == nil || !strings.Contains(err.Error(), "插件尚未安装") {
		t.Fatalf("未安装插件应报错，得到: %v", err)
	}
	if st := m.Status(cfg, 10); st.Running || !strings.Contains(st.LastError, "插件尚未安装") {
		t.Errorf("状态应记录未安装错误: %+v", st)
	}

	// 模拟已安装二进制但未上传 .ovpn
	bin := cfg.BinaryPathResolved()
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(cfg); err == nil || !strings.Contains(err.Error(), ".ovpn") {
		t.Fatalf("未上传 ovpn 应报错，得到: %v", err)
	}

	// 上传 ovpn 后，需要账号密码（dummyOvpn 含 auth-user-pass）
	if _, err := SaveOvpn(dir, dummyOvpn); err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(cfg); err == nil || !strings.Contains(err.Error(), "auth-user-pass") {
		t.Fatalf("缺少账号密码应报错，得到: %v", err)
	}
	if err := SaveAuth(dir, "u", "p"); err != nil {
		t.Fatal(err)
	}
	// 测试环境没有可用的 aarch64 openvpn 二进制，启动会失败并记录错误（不应 panic）
	_ = m.Apply(cfg)
	st = m.Status(cfg, 5)
	if !st.Installed || !st.OvpnUploaded || !st.AuthSaved {
		t.Errorf("状态字段错误: %+v", st)
	}
}

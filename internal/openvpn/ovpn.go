package openvpn

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Remote 表示 .ovpn 中的一条 remote 指令。
type Remote struct {
	Host  string `json:"host"`
	Port  string `json:"port"`
	Proto string `json:"proto,omitempty"`
}

// Info .ovpn 配置的解析结果（不含任何私钥/预共享密钥内容，可安全返回给前端）。
type Info struct {
	Remotes       []Remote `json:"remotes"`
	Dev           string   `json:"dev"`
	Proto         string   `json:"proto"`
	HasUserPass   bool     `json:"has_user_pass"`
	InlineAuth    bool     `json:"inline_auth"` // 内联 <auth-user-pass> 凭据
	HasPrivateKey bool     `json:"has_private_key"`
	HasCert       bool     `json:"has_cert"`
	HasCA         bool     `json:"has_ca"`
	HasTLSAuth    bool     `json:"has_tls_auth"`
	HasTLSCrypt   bool     `json:"has_tls_crypt"`
	Bytes         int      `json:"bytes"`
}

// secretTags 视为敏感、脱敏时需抹掉内容的 inline 块标签。
// key/tls-auth/tls-crypt 为私钥或预共享静态密钥；auth-user-pass 为内联账号密码。
var secretTags = map[string]bool{
	"key":            true,
	"tls-auth":       true,
	"tls-crypt":      true,
	"tls-crypt-v2":   true,
	"secret":         true,
	"auth-user-pass": true,
}

// inlineBlockRe 匹配 <tag ...> ... </tag> 形式的 inline 块。
var inlineBlockRe = regexp.MustCompile(`(?s)<([a-zA-Z0-9_-]+)(?:\s[^>]*)?>(.*?)</([a-zA-Z0-9_-]+)\s*>`)

// ParseInfo 解析 .ovpn 文本，提取连接信息与结构标记（不暴露任何密钥内容）。
func ParseInfo(content string) Info {
	info := Info{Bytes: len(content)}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inBlock := ""
	var blockBuf []string
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if inBlock != "" {
			if strings.HasPrefix(line, "</") && strings.EqualFold(strings.TrimSuffix(strings.TrimPrefix(line, "</"), ">"), inBlock) {
				body := strings.TrimSpace(strings.Join(blockBuf, "\n"))
				fillBlockInfo(&info, inBlock, body)
				inBlock = ""
				blockBuf = nil
				continue
			}
			blockBuf = append(blockBuf, raw)
			continue
		}
		if strings.HasPrefix(line, "<") && strings.HasSuffix(line, ">") && !strings.HasPrefix(line, "</") {
			tag := strings.TrimSuffix(strings.TrimPrefix(line, "<"), ">")
			fields := strings.Fields(tag)
			if len(fields) > 0 {
				tag = strings.ToLower(fields[0])
				// 单行自闭合（如 <ca></ca>）——若同一行包含闭合标签，直接当作完整块处理
				if idx := strings.LastIndex(line, "</"); idx > 0 {
					body := line[strings.Index(line, ">")+1 : idx]
					fillBlockInfo(&info, tag, strings.TrimSpace(body))
					continue
				}
				inBlock = tag
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		key := strings.ToLower(fields[0])
		switch key {
		case "remote":
			if len(fields) >= 2 {
				r := Remote{Host: fields[1], Port: "1194"}
				if len(fields) >= 3 {
					if isNumeric(fields[2]) {
						r.Port = fields[2]
						if len(fields) >= 4 {
							r.Proto = fields[3]
						}
					} else {
						r.Proto = fields[2]
					}
				}
				info.Remotes = append(info.Remotes, r)
			}
		case "dev":
			if len(fields) >= 2 {
				info.Dev = fields[1]
			}
		case "proto":
			if len(fields) >= 2 {
				info.Proto = fields[1]
			}
		case "auth-user-pass":
			info.HasUserPass = true
		}
	}
	return info
}

func fillBlockInfo(info *Info, tag, body string) {
	hasContent := strings.TrimSpace(body) != ""
	switch strings.ToLower(tag) {
	case "key":
		if hasContent {
			info.HasPrivateKey = true
		}
	case "cert":
		if hasContent {
			info.HasCert = true
		}
	case "ca":
		if hasContent {
			info.HasCA = true
		}
	case "tls-auth":
		if hasContent {
			info.HasTLSAuth = true
		}
	case "tls-crypt", "tls-crypt-v2":
		if hasContent {
			info.HasTLSCrypt = true
		}
	case "auth-user-pass":
		if hasContent {
			info.HasUserPass = true
			info.InlineAuth = true
		}
	}
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Sanitize 返回删除了敏感块内容（私钥 / tls-auth / tls-crypt / 内联账密）的 .ovpn 文本，
// 以及被脱敏的标签列表。用于展示、日志与测试，绝不能把完整私钥写入仓库或接口响应。
func Sanitize(content string) (string, []string) {
	var tags []string
	seen := map[string]bool{}
	out := inlineBlockRe.ReplaceAllStringFunc(content, func(m string) string {
		sub := inlineBlockRe.FindStringSubmatch(m)
		if len(sub) < 4 {
			return m
		}
		tag := strings.ToLower(sub[1])
		if !secretTags[tag] {
			return m
		}
		if !seen[tag] {
			seen[tag] = true
			tags = append(tags, tag)
		}
		open := m[:strings.Index(m, ">")+1]
		return open + "\n[已脱敏]\n</" + sub[3] + ">"
	})
	return out, tags
}

// runtimeStripKeys 生成运行时配置时需要剥离的原始指令（由程序统一接管/重写）。
var runtimeStripKeys = map[string]bool{
	"redirect-gateway": true, "redirect-private": true,
	"route": true, "route-ipv6": true, "route-gateway": true, "route-metric": true, "route-delay": true,
	"up": true, "down": true, "route-up": true, "route-pre-down": true,
	"ipchange": true, "learn-address": true, "client-connect": true, "client-disconnect": true,
	"tls-verify": true, "script-security": true,
	"daemon": true, "log": true, "log-append": true, "writepid": true, "status": true, "status-version": true,
	"syslog": true, "user": true, "group": true,
	"dev": true, "dev-type": true, "auth-user-pass": true, "verb": true,
}

const runtimeMarker = "# --- wan-manager generated runtime options ---"

// GenerateRuntimeConfig 基于用户上传的 .ovpn 生成实际交给 openvpn 的运行时配置：
//   - 保持 inline 证书/私钥块（仅落盘在路由器本地 0600 文件，不经 API 返回）
//   - 剥离服务端/客户端自带的 redirect-gateway、route、up/down 脚本、daemon/log 等指令，
//     由 wan-manager 通过 ip rule + 独立路由表接管分流（route-nopull 防止服务端推送覆盖）
//   - 统一使用 tun 设备；如提供 authPath 则追加 auth-user-pass <authPath>
func GenerateRuntimeConfig(content, authPath string) (string, error) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	info := ParseInfo(content)
	if len(info.Remotes) == 0 {
		return "", fmt.Errorf(".ovpn 配置中缺少 remote 指令")
	}
	if strings.HasPrefix(strings.ToLower(info.Dev), "tap") {
		return "", fmt.Errorf("仅支持 tun 模式，当前配置 dev %s 不受支持", info.Dev)
	}

	var out []string
	lines := strings.Split(content, "\n")
	inBlock := ""
	skipBlock := false
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if inBlock != "" {
			if strings.HasPrefix(line, "</") && strings.EqualFold(strings.TrimSuffix(strings.TrimPrefix(line, "</"), ">"), inBlock) {
				if !skipBlock {
					out = append(out, raw)
				}
				inBlock = ""
				skipBlock = false
				continue
			}
			if !skipBlock {
				out = append(out, raw)
			}
			continue
		}
		if strings.HasPrefix(line, "<") && strings.HasSuffix(line, ">") && !strings.HasPrefix(line, "</") {
			tag := strings.ToLower(strings.Fields(strings.TrimSuffix(strings.TrimPrefix(line, "<"), ">"))[0])
			// 内联 auth-user-pass 在提供了独立账号密码文件时移除（否则保留内联凭据）
			if tag == "auth-user-pass" && authPath != "" {
				if idx := strings.LastIndex(line, "</"); idx > 0 {
					continue
				}
				inBlock = tag
				skipBlock = true
				continue
			}
			out = append(out, raw)
			if !strings.Contains(line, "</") {
				inBlock = tag
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			out = append(out, raw)
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if runtimeStripKeys[strings.ToLower(fields[0])] {
			continue
		}
		out = append(out, raw)
	}

	var b strings.Builder
	for _, l := range out {
		b.WriteString(strings.TrimRight(l, " \t"))
		b.WriteString("\n")
	}
	b.WriteString("\n")
	b.WriteString(runtimeMarker)
	b.WriteString("\n")
	b.WriteString("dev tun\n")
	b.WriteString("dev-type tun\n")
	b.WriteString("route-nopull\n")
	b.WriteString("script-security 0\n")
	b.WriteString("verb 3\n")
	b.WriteString("auth-nocache\n")
	if authPath != "" {
		b.WriteString("auth-user-pass " + authPath + "\n")
	}
	return b.String(), nil
}

// 数据目录内的固定文件名。
const (
	ovpnFileName    = "client.ovpn"
	authFileName    = "auth.txt"
	runtimeFileName = "runtime.ovpn"
	logFileName     = "openvpn.log"
)

// OvpnPath 返回上传的 .ovpn 保存路径。
func OvpnPath(dataDir string) string { return filepath.Join(dataDir, ovpnFileName) }

// AuthPath 返回账号密码文件路径（每行一项：用户名、密码）。
func AuthPath(dataDir string) string { return filepath.Join(dataDir, authFileName) }

// RuntimePath 返回生成的运行时配置路径。
func RuntimePath(dataDir string) string { return filepath.Join(dataDir, runtimeFileName) }

// LogPath 返回插件日志文件路径。
func LogPath(dataDir string) string { return filepath.Join(dataDir, logFileName) }

// EnsureDataDir 创建插件数据目录（0700，仅 root 可访问）。
func EnsureDataDir(dataDir string) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("创建 OpenVPN 数据目录失败: %w", err)
	}
	_ = os.Chmod(dataDir, 0o700)
	return nil
}

// validateOvpnContent 校验 .ovpn 内容并返回解析信息（不落盘）。
func validateOvpnContent(content string) (Info, error) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if strings.TrimSpace(content) == "" {
		return Info{}, fmt.Errorf(".ovpn 内容不能为空")
	}
	if len(content) > 2<<20 {
		return Info{}, fmt.Errorf(".ovpn 文件过大（上限 2MB）")
	}
	info := ParseInfo(content)
	if len(info.Remotes) == 0 {
		return Info{}, fmt.Errorf(".ovpn 配置中缺少 remote 指令")
	}
	if strings.HasPrefix(strings.ToLower(info.Dev), "tap") {
		return Info{}, fmt.Errorf("仅支持 tun 模式（当前配置 dev %s）", info.Dev)
	}
	return info, nil
}

// SaveOvpn 校验并保存上传的 .ovpn 内容（0600），返回不包含密钥的解析信息。
func SaveOvpn(dataDir, content string) (Info, error) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	info, err := validateOvpnContent(content)
	if err != nil {
		return Info{}, err
	}
	if err := EnsureDataDir(dataDir); err != nil {
		return Info{}, err
	}
	if err := writeFileAtomic(OvpnPath(dataDir), []byte(content), 0o600); err != nil {
		return Info{}, fmt.Errorf("保存 .ovpn 失败: %w", err)
	}
	// 配置变更后旧的运行时配置失效
	_ = os.Remove(RuntimePath(dataDir))
	return info, nil
}

// ReadOvpn 读取已保存的 .ovpn 内容。
func ReadOvpn(dataDir string) (string, error) {
	b, err := os.ReadFile(OvpnPath(dataDir))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// SaveAuth 保存 OpenVPN 账号密码（0600）；用户名密码均为空时删除账号密码文件。
func SaveAuth(dataDir, username, password string) error {
	username = strings.TrimSpace(username)
	if username == "" && password == "" {
		if err := os.Remove(AuthPath(dataDir)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if strings.ContainsAny(username, "\r\n") || strings.ContainsAny(password, "\r\n") {
		return fmt.Errorf("用户名/密码不能包含换行符")
	}
	if username == "" || password == "" {
		return fmt.Errorf("用户名与密码需同时填写")
	}
	if err := EnsureDataDir(dataDir); err != nil {
		return err
	}
	content := username + "\n" + password + "\n"
	if err := writeFileAtomic(AuthPath(dataDir), []byte(content), 0o600); err != nil {
		return fmt.Errorf("保存账号密码失败: %w", err)
	}
	_ = os.Remove(RuntimePath(dataDir))
	return nil
}

// HasAuth 返回是否已保存账号密码文件。
func HasAuth(dataDir string) bool {
	fi, err := os.Stat(AuthPath(dataDir))
	return err == nil && fi.Size() > 0
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	_ = os.Chmod(tmp, perm)
	return os.Rename(tmp, path)
}

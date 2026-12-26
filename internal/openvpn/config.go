// Package openvpn 实现可选的 OpenVPN 客户端插件：
//   - 配置模型与默认值（保存于 routing.toml 的 [openvpn] 段）
//   - .ovpn 配置解析、脱敏（私钥/预共享密钥不会通过 API 返回）与运行时配置生成
//   - OpenVPN 可执行文件插件下载（OpenWrt 官方软件源 .ipk，或自定义 download_url，sha256 校验）
//   - OpenVPN 进程生命周期管理（启动/停止/自动重连/日志采集/连接状态）
package openvpn

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

const (
	// ModeSplit 按规则分流：仅命中设备/源 IP/目标 IP/域名的流量走 VPN
	ModeSplit = "split"
	// ModeGlobal 全局模式：LAN 下所有转发流量都走 VPN
	ModeGlobal = "global"

	// DefaultTable 默认 VPN 路由表编号（避开 WAN_MANAGER 的 100/101 与 ShellClash 的 200/201/2022）
	DefaultTable = 102
	// DefaultLanInterface 默认 LAN 接口名（OpenWrt 通常为 br-lan）
	DefaultLanInterface = "br-lan"
	// DefaultDataDirName 默认插件数据目录名（位于可执行文件同目录下）
	DefaultDataDirName = "openvpn"
)

// 保留路由表：WAN_MANAGER 使用 100/101，ShellClash 使用 200/201/2022，
// 253/254/255 为内核默认/主/本地表，不能用于 VPN 分流。
var reservedTables = map[int]bool{
	100: true, 101: true,
	200: true, 201: true, 2022: true,
	253: true, 254: true, 255: true,
}

// Rule 一条 VPN 分流规则：任一字段匹配即走 VPN。
// 同一规则内各字段是「或」关系，不同规则合并生效。
type Rule struct {
	Name    string   `toml:"name" json:"name"`
	Enabled bool     `toml:"enabled" json:"enabled"`
	Devices []string `toml:"devices" json:"devices"` // 源设备 MAC 地址
	SrcIPs  []string `toml:"src_ips" json:"src_ips"` // 源 IP / CIDR（LAN 设备地址）
	DstIPs  []string `toml:"dst_ips" json:"dst_ips"` // 目标 IP / CIDR
	Domains []string `toml:"domains" json:"domains"` // 目标域名（dnsmasq ipset 联动，需配置 dnsmasq_conf_dir）
}

// Config routing.toml 的 [openvpn] 段。
type Config struct {
	Enabled       bool   `toml:"enabled" json:"enabled"`               // 是否启用 OpenVPN 客户端（有配置项连接时为 true）
	ActiveProfile string `toml:"active_profile" json:"active_profile"` // 当前选中/连接的配置项 ID（空=未连接；启用时为空则兼容旧版单文件）
	Mode          string `toml:"mode" json:"mode"`                     // split（规则分流，默认）或 global（全局）
	BindWAN       string `toml:"bind_wan" json:"bind_wan"`             // 连接服务端使用的底层物理 WAN 名（空则取第一个 WAN）
	LanInterface  string `toml:"lan_interface" json:"lan_interface"`   // LAN 接口名（默认 br-lan）
	BlockIPv6     bool   `toml:"block_ipv6" json:"block_ipv6"`         // 连接期间阻断转发 IPv6，防止 IPv6 泄漏
	Table         int    `toml:"table" json:"table"`                   // VPN 路由表编号（默认 102）
	DataDir       string `toml:"data_dir" json:"data_dir"`             // 插件数据目录（默认 <可执行文件目录>/openvpn）
	BinaryPath    string `toml:"binary_path" json:"binary_path"`       // openvpn 可执行文件（默认 <data_dir>/bin/openvpn）
	DownloadURL   string `toml:"download_url" json:"download_url"`     // 自定义插件下载地址（留空时使用 OpenWrt 软件源 .ipk；自定义需配套 <url>.sha256）
	Rules         []Rule `toml:"rules" json:"rules"`                   // 分流规则（split 模式生效）
}

// DefaultConfig 返回默认 OpenVPN 配置（默认关闭，不内嵌任何二进制）。
func DefaultConfig() Config {
	return Config{
		Enabled:      false,
		Mode:         ModeSplit,
		LanInterface: DefaultLanInterface,
		Table:        DefaultTable,
		Rules:        []Rule{},
	}
}

// Normalize 补齐默认值并纠正非法字段（用于加载/保存配置时保持健壮）。
func (c *Config) Normalize() {
	if c.Mode != ModeGlobal && c.Mode != ModeSplit {
		c.Mode = ModeSplit
	}
	c.ActiveProfile = strings.TrimSpace(c.ActiveProfile)
	c.LanInterface = strings.TrimSpace(c.LanInterface)
	if c.LanInterface == "" || !validIfaceName(c.LanInterface) {
		c.LanInterface = DefaultLanInterface
	}
	if c.Table == 0 {
		c.Table = DefaultTable
	}
	if c.Table < 1 || c.Table > 252 || reservedTables[c.Table] {
		c.Table = DefaultTable
	}
	c.BindWAN = strings.TrimSpace(c.BindWAN)
	c.DataDir = strings.TrimSpace(c.DataDir)
	c.BinaryPath = strings.TrimSpace(c.BinaryPath)
	c.DownloadURL = strings.TrimSpace(c.DownloadURL)
	if c.Rules == nil {
		c.Rules = []Rule{}
	}
	for i := range c.Rules {
		c.Rules[i].Normalize()
	}
}

// Validate 校验配置（API 保存前调用），返回可读错误。
func (c *Config) Validate() error {
	if c.Mode != ModeGlobal && c.Mode != ModeSplit {
		return fmt.Errorf("mode 只能是 split 或 global")
	}
	if c.LanInterface != "" && !validIfaceName(c.LanInterface) {
		return fmt.Errorf("lan_interface 非法: %q", c.LanInterface)
	}
	if c.Table != 0 {
		if c.Table < 1 || c.Table > 252 {
			return fmt.Errorf("table 必须在 1-252 之间")
		}
		if reservedTables[c.Table] {
			return fmt.Errorf("table %d 为保留路由表（WAN_MANAGER/ShellClash/内核），请换一个（默认 %d）", c.Table, DefaultTable)
		}
	}
	seen := make(map[string]bool, len(c.Rules))
	for i := range c.Rules {
		r := c.Rules[i]
		if err := ValidateRule(&r); err != nil {
			return fmt.Errorf("规则 #%d: %w", i+1, err)
		}
		if r.Name == "" {
			return fmt.Errorf("规则 #%d 名称不能为空", i+1)
		}
		if seen[r.Name] {
			return fmt.Errorf("规则名称重复: %s", r.Name)
		}
		seen[r.Name] = true
	}
	return nil
}

func validIfaceName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// Normalize 规范化单条规则（去除空项、MAC 转大写、IP 转为规范 CIDR、域名去空格）。
// 非法项会被忽略（适合加载历史/手工编辑的配置文件）。
func (r *Rule) Normalize() {
	r.Name = strings.TrimSpace(r.Name)
	r.Devices = normalizeList(r.Devices, func(s string) (string, bool) {
		mac := NormalizeMAC(s)
		return mac, mac != ""
	})
	r.SrcIPs = normalizeList(r.SrcIPs, NormalizeCIDR)
	r.DstIPs = normalizeList(r.DstIPs, NormalizeCIDR)
	r.Domains = normalizeList(r.Domains, func(s string) (string, bool) {
		d := strings.TrimSpace(s)
		if d == "" || strings.ContainsAny(d, " \t/\"'") {
			return "", false
		}
		return d, true
	})
	if r.Devices == nil {
		r.Devices = []string{}
	}
	if r.SrcIPs == nil {
		r.SrcIPs = []string{}
	}
	if r.DstIPs == nil {
		r.DstIPs = []string{}
	}
	if r.Domains == nil {
		r.Domains = []string{}
	}
}

// ValidateRule 校验并规范化单条规则（API 保存前调用）。
func ValidateRule(r *Rule) error {
	r.Name = strings.TrimSpace(r.Name)
	devices := make([]string, 0, len(r.Devices))
	for _, d := range r.Devices {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		mac := NormalizeMAC(d)
		if mac == "" {
			return fmt.Errorf("无效 MAC 地址: %q", d)
		}
		devices = append(devices, mac)
	}
	src := make([]string, 0, len(r.SrcIPs))
	for _, ip := range r.SrcIPs {
		ip = strings.TrimSpace(ip)
		if ip == "" {
			continue
		}
		cidr, ok := NormalizeCIDR(ip)
		if !ok {
			return fmt.Errorf("无效源 IP/CIDR: %q", ip)
		}
		src = append(src, cidr)
	}
	dst := make([]string, 0, len(r.DstIPs))
	for _, ip := range r.DstIPs {
		ip = strings.TrimSpace(ip)
		if ip == "" {
			continue
		}
		cidr, ok := NormalizeCIDR(ip)
		if !ok {
			return fmt.Errorf("无效目标 IP/CIDR: %q", ip)
		}
		dst = append(dst, cidr)
	}
	domains := make([]string, 0, len(r.Domains))
	for _, d := range r.Domains {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if strings.ContainsAny(d, " \t/\"'") {
			return fmt.Errorf("无效域名: %q", d)
		}
		domains = append(domains, d)
	}
	r.Devices = dedupStrings(devices)
	r.SrcIPs = dedupStrings(src)
	r.DstIPs = dedupStrings(dst)
	r.Domains = dedupStrings(domains)
	return nil
}

func normalizeList(in []string, fn func(string) (string, bool)) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if v, ok := fn(s); ok && v != "" {
			out = append(out, v)
		}
	}
	return dedupStrings(out)
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// NormalizeMAC 把 MAC 地址规范为 6 组大写十六进制、冒号分隔形式；非法返回空串。
func NormalizeMAC(mac string) string {
	mac = strings.TrimSpace(strings.ToLower(mac))
	mac = strings.ReplaceAll(mac, "-", ":")
	parts := strings.Split(mac, ":")
	if len(parts) != 6 {
		return ""
	}
	for i, p := range parts {
		if len(p) == 1 {
			p = "0" + p
		}
		if len(p) != 2 {
			return ""
		}
		for _, c := range p {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return ""
			}
		}
		parts[i] = strings.ToUpper(p)
	}
	return strings.Join(parts, ":")
}

// NormalizeCIDR 把 IP 或 CIDR 规范为带前缀长度的形式（IPv4 裸 IP -> /32，IPv6 -> /128）。
func NormalizeCIDR(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	if strings.Contains(s, "/") {
		_, ipnet, err := net.ParseCIDR(s)
		if err != nil {
			return "", false
		}
		return ipnet.String(), true
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return "", false
	}
	if v4 := ip.To4(); v4 != nil {
		return fmt.Sprintf("%s/32", v4.String()), true
	}
	return fmt.Sprintf("%s/128", ip.String()), true
}

// exeDir 返回可执行文件所在目录；失败时退回当前工作目录。
func exeDir() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Dir(exe)
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

// DataDirResolved 返回插件数据目录的绝对路径（默认 <可执行文件目录>/openvpn）。
func (c *Config) DataDirResolved() string {
	dir := strings.TrimSpace(c.DataDir)
	if dir == "" {
		return filepath.Join(exeDir(), DefaultDataDirName)
	}
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	return filepath.Join(exeDir(), dir)
}

// BinaryPathResolved 返回 openvpn 可执行文件路径（默认 <data_dir>/bin/openvpn）。
func (c *Config) BinaryPathResolved() string {
	if p := strings.TrimSpace(c.BinaryPath); p != "" {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(c.DataDirResolved(), p)
	}
	return filepath.Join(c.DataDirResolved(), "bin", "openvpn")
}

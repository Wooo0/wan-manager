package routing

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

// StaticRoute 用户在面板里维护的自定义静态路由（持久化到 routing.toml 的 [[static_routes]]）。
// 通过 ip route replace 写入系统主路由表；无论策略路由总开关是否开启都会生效。
type StaticRoute struct {
	Name    string `toml:"name" json:"name"`       // 规则名称（仅作标识/展示）
	Target  string `toml:"target" json:"target"`   // 目标网段（CIDR 或单个 IP，保存时规范化为 CIDR）
	Via     string `toml:"via" json:"via"`         // 网关地址；与 dev 至少填写一个
	Dev     string `toml:"dev" json:"dev"`         // 出接口设备名（如 pppoe-wan_2 / br-lan）
	Metric  int    `toml:"metric" json:"metric"`   // 跃点数，0 表示不指定
	Enabled bool   `toml:"enabled" json:"enabled"` // 是否启用
}

// SystemStaticRoute 系统当前的路由条目（只读展示）：
// 来源包括 OpenWrt /etc/config/network 的 config route 段与内核主路由表
// （默认路由、直连路由与内核静态路由，用 Kind 区分）。
type SystemStaticRoute struct {
	Name    string `json:"name"`
	Target  string `json:"target"`
	Via     string `json:"via"`
	Dev     string `json:"dev"`
	Metric  int    `json:"metric,omitempty"`
	Table   string `json:"table,omitempty"`
	Proto   string `json:"proto,omitempty"`
	Kind    string `json:"kind"`   // config=OpenWrt 静态配置，static=内核静态路由，default=默认路由，connected=直连路由
	Source  string `json:"source"` // network=OpenWrt 配置，network6=OpenWrt v6 配置，kernel=内核路由表
	Enabled bool   `json:"enabled"`
	Raw     string `json:"raw,omitempty"`
}

const (
	openwrtNetworkConfig = "/etc/config/network"
)

// NormalizeStaticRoute 校验并规范化一条自定义静态路由。
func NormalizeStaticRoute(r *StaticRoute) error {
	r.Name = strings.TrimSpace(r.Name)
	r.Target = strings.TrimSpace(r.Target)
	r.Via = strings.TrimSpace(r.Via)
	r.Dev = strings.TrimSpace(r.Dev)

	if r.Target == "" {
		return fmt.Errorf("目标网段不能为空")
	}
	target, err := normalizeTarget(r.Target)
	if err != nil {
		return err
	}
	r.Target = target
	if r.Name == "" {
		r.Name = r.Target
	}

	if r.Via == "" && r.Dev == "" {
		return fmt.Errorf("网关和出接口至少填写一个")
	}
	if r.Via != "" {
		ip := net.ParseIP(r.Via)
		if ip == nil {
			return fmt.Errorf("网关地址格式无效: %s", r.Via)
		}
		targetV6 := targetIsV6(r.Target)
		if targetV6 != (ip.To4() == nil) {
			return fmt.Errorf("网关与目标网段地址族不一致")
		}
	}
	if r.Dev != "" {
		if err := validateDevName(r.Dev); err != nil {
			return err
		}
	}
	if r.Metric < 0 {
		return fmt.Errorf("跃点数不能为负数")
	}
	return nil
}

// normalizeTarget 把目标网段规范化为 CIDR；裸 IP 按 /32（IPv6 为 /128）处理。
func normalizeTarget(target string) (string, error) {
	if !strings.Contains(target, "/") {
		ip := net.ParseIP(target)
		if ip == nil {
			return "", fmt.Errorf("目标网段格式无效: %s", target)
		}
		if ip.To4() != nil {
			return ip.String() + "/32", nil
		}
		return ip.String() + "/128", nil
	}
	_, ipnet, err := net.ParseCIDR(target)
	if err != nil {
		return "", fmt.Errorf("目标网段格式无效: %s", target)
	}
	return ipnet.String(), nil
}

// validateDevName 校验出接口设备名长度与字符，避免非法参数进入 ip route 命令。
func validateDevName(dev string) error {
	if len(dev) > 15 {
		return fmt.Errorf("出接口名称过长（最多 15 个字符）")
	}
	for _, c := range dev {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == ':' || c == '@' {
			continue
		}
		return fmt.Errorf("出接口名称包含非法字符: %s", dev)
	}
	return nil
}

// targetIsV6 判断规范化后的目标网段是否为 IPv6。
func targetIsV6(target string) bool {
	ip, _, err := net.ParseCIDR(target)
	if err == nil {
		return ip.To4() == nil
	}
	ip = net.ParseIP(target)
	return ip != nil && ip.To4() == nil
}

// StaticRouteKey 生成用于去重/匹配的键（目标网段 + 网关 + 出接口）。
func StaticRouteKey(target, via, dev string) string {
	return target + "|" + via + "|" + dev
}

// staticRouteCommand 生成应用静态路由的 ip 命令参数（ip route replace ...）。
func staticRouteCommand(r StaticRoute) (string, []string) {
	args := []string{}
	if targetIsV6(r.Target) {
		args = append(args, "-6")
	}
	args = append(args, "route", "replace", r.Target)
	if r.Via != "" {
		args = append(args, "via", r.Via)
	}
	if r.Dev != "" {
		args = append(args, "dev", r.Dev)
	}
	if r.Metric > 0 {
		args = append(args, "metric", strconv.Itoa(r.Metric))
	}
	return "ip", args
}

// staticRouteDelCommand 生成清理静态路由的 ip 命令参数（ip route del ...）。
func staticRouteDelCommand(r StaticRoute) (string, []string) {
	args := []string{}
	if targetIsV6(r.Target) {
		args = append(args, "-6")
	}
	args = append(args, "route", "del", r.Target)
	if r.Via != "" {
		args = append(args, "via", r.Via)
	}
	if r.Dev != "" {
		args = append(args, "dev", r.Dev)
	}
	if r.Metric > 0 {
		args = append(args, "metric", strconv.Itoa(r.Metric))
	}
	return "ip", args
}

// applyStaticRoutesLocked 应用配置里启用的自定义静态路由。
// 调用方必须已持有 m.mu 写锁（Start/Reload）。
func (m *Manager) applyStaticRoutesLocked() {
	applied := make([]StaticRoute, 0, len(m.config.StaticRoutes))
	for _, route := range m.config.StaticRoutes {
		if !route.Enabled {
			continue
		}
		if err := NormalizeStaticRoute(&route); err != nil {
			log.Printf("静态路由 %s 配置无效，已跳过: %v", route.Name, err)
			continue
		}
		name, args := staticRouteCommand(route)
		if err := m.runCmd(name, args...); err != nil {
			log.Printf("应用静态路由 %s (%s) 失败: %v", route.Name, route.Target, err)
			continue
		}
		applied = append(applied, route)
		if route.Via != "" && route.Dev != "" {
			log.Printf("静态路由已应用: %s -> %s via %s dev %s", route.Name, route.Target, route.Via, route.Dev)
		} else if route.Via != "" {
			log.Printf("静态路由已应用: %s -> %s via %s", route.Name, route.Target, route.Via)
		} else {
			log.Printf("静态路由已应用: %s -> %s dev %s", route.Name, route.Target, route.Dev)
		}
	}
	m.appliedStaticRoutes = applied
}

// cleanupStaticRoutesLocked 清理之前由本管理器应用的自定义静态路由。
// 调用方必须已持有 m.mu 写锁（Stop/Reload）。
func (m *Manager) cleanupStaticRoutesLocked() {
	for _, route := range m.appliedStaticRoutes {
		name, args := staticRouteDelCommand(route)
		if err := m.runCmd(name, args...); err != nil {
			log.Printf("清理静态路由 %s (%s) 失败: %v", route.Name, route.Target, err)
		}
	}
	m.appliedStaticRoutes = nil
}

// AppliedStaticRoutes 返回最近一次成功应用的自定义静态路由快照。
func (m *Manager) AppliedStaticRoutes() []StaticRoute {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]StaticRoute(nil), m.appliedStaticRoutes...)
}

// WANInterfaces 返回所有 WAN 的实际设备名（去重、排序），供静态路由出接口下拉参考。
func (m *Manager) WANInterfaces() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	seen := make(map[string]bool, len(m.wanInterface))
	out := make([]string, 0, len(m.wanInterface))
	for _, iface := range m.wanInterface {
		if iface == "" || seen[iface] {
			continue
		}
		seen[iface] = true
		out = append(out, iface)
	}
	sort.Strings(out)
	return out
}

// ListSystemStaticRoutes 读取系统静态路由（OpenWrt 网络配置 + 内核主路由表）。
func ListSystemStaticRoutes() []SystemStaticRoute {
	uci := loadNetworkConfigStaticRoutes()
	kernel := loadKernelStaticRoutes()

	seen := make(map[string]bool, len(uci))
	out := make([]SystemStaticRoute, 0, len(uci)+len(kernel))
	for _, r := range uci {
		out = append(out, r)
		seen[systemRouteKey(r)] = true
	}
	for _, r := range kernel {
		key := systemRouteKey(r)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	// 展示顺序：OpenWrt 静态配置 -> 内核静态路由 -> 默认路由 -> 直连路由
	sort.SliceStable(out, func(i, j int) bool {
		return systemRouteKindOrder(out[i].Kind) < systemRouteKindOrder(out[j].Kind)
	})
	return out
}

func systemRouteKindOrder(kind string) int {
	switch kind {
	case "config":
		return 0
	case "static":
		return 1
	case "default":
		return 2
	case "connected":
		return 3
	default:
		return 1
	}
}

func systemRouteKey(r SystemStaticRoute) string {
	return r.Target + "|" + r.Via + "|" + r.Dev + "|" + r.Table
}

func loadNetworkConfigStaticRoutes() []SystemStaticRoute {
	data, err := os.ReadFile(openwrtNetworkConfig)
	if err != nil {
		return nil
	}
	return parseNetworkStaticRoutes(string(data))
}

func loadKernelStaticRoutes() []SystemStaticRoute {
	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", "route", "show").Output()
	if err != nil {
		return nil
	}
	return parseKernelStaticRoutes(string(out))
}

// parseNetworkStaticRoutes 解析 OpenWrt /etc/config/network 中的 config route / route6 段。
func parseNetworkStaticRoutes(content string) []SystemStaticRoute {
	var out []SystemStaticRoute
	var (
		inRoute  bool
		routeTyp string
		section  string
		target   string
		netmask  string
		gateway  string
		iface    string
		metric   int
		table    string
		proto    string
		disabled bool
	)

	flush := func() {
		if !inRoute {
			return
		}
		inRoute = false
		if target == "" {
			return
		}
		cidr := ""
		if strings.Contains(target, "/") {
			if n, err := normalizeTarget(target); err == nil {
				cidr = n
			}
		} else if routeTyp == "route6" {
			if n, err := normalizeTarget(target); err == nil {
				cidr = n
			}
		} else if netmask != "" {
			if n, ok := ipv4WithNetmask(target, netmask); ok {
				cidr = n
			}
		} else if n, err := normalizeTarget(target); err == nil {
			cidr = n
		}
		if cidr == "" {
			return
		}
		name := section
		if name == "" {
			name = cidr
		}
		src := "network"
		if routeTyp == "route6" {
			src = "network6"
		}
		out = append(out, SystemStaticRoute{
			Name:    name,
			Target:  cidr,
			Via:     gateway,
			Dev:     iface,
			Metric:  metric,
			Table:   table,
			Proto:   proto,
			Kind:    "config",
			Source:  src,
			Enabled: !disabled,
			Raw:     fmt.Sprintf("%s -> %s", target, firstNonEmpty(gateway, iface)),
		})
	}

	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "config ") {
			flush()
			fields := strings.Fields(line)
			routeTyp = ""
			section = ""
			target, netmask, gateway, iface, table, proto = "", "", "", "", "", ""
			metric = 0
			disabled = false
			if len(fields) >= 2 && (fields[1] == "route" || fields[1] == "route6") {
				inRoute = true
				routeTyp = fields[1]
				if len(fields) >= 3 {
					section = strings.Trim(strings.Join(fields[2:], " "), "'\"")
				}
			}
			continue
		}
		if !inRoute || !strings.HasPrefix(line, "option ") {
			continue
		}
		parts := strings.SplitN(line, " ", 3)
		if len(parts) < 3 {
			continue
		}
		key := strings.TrimSpace(parts[1])
		val := strings.Trim(strings.TrimSpace(parts[2]), "'\"")
		switch key {
		case "target":
			target = val
		case "netmask":
			netmask = val
		case "gateway", "via":
			gateway = val
		case "interface", "dev":
			iface = val
		case "metric":
			metric, _ = strconv.Atoi(val)
		case "table":
			table = val
		case "type":
			proto = val
		case "disabled":
			disabled = val == "1" || strings.EqualFold(val, "true")
		}
	}
	flush()
	return out
}

// ipv4WithNetmask 把 target + 点分十进制 netmask 转成 CIDR（如 192.168.2.0 + 255.255.255.0）。
func ipv4WithNetmask(target, netmask string) (string, bool) {
	ip := net.ParseIP(target).To4()
	if ip == nil {
		return "", false
	}
	maskIP := net.ParseIP(netmask).To4()
	if maskIP == nil {
		return "", false
	}
	mask := net.IPMask(maskIP)
	ones, bits := mask.Size()
	if bits != 32 {
		return "", false
	}
	ipnet := &net.IPNet{IP: ip.Mask(mask), Mask: mask}
	if ones < 0 {
		return "", false
	}
	return ipnet.String(), true
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// parseKernelStaticRoutes 解析 `ip route show` 主路由表输出：
// 保留默认路由（default）、直连路由（proto kernel）与内核静态路由，并用 Kind 区分；
// 过滤 local/broadcast/multicast 等非主路由表条目。
func parseKernelStaticRoutes(output string) []SystemStaticRoute {
	var out []SystemStaticRoute
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		target := fields[0]
		switch target {
		case "local", "broadcast", "multicast", "anycast", "unreachable", "blackhole", "prohibit", "throw", "nat":
			continue
		}
		if strings.HasPrefix(target, "ff00:") || target == "ff00::/8" {
			continue
		}

		kind := "static"
		if target == "default" {
			target = "0.0.0.0/0"
			kind = "default"
		}

		r := SystemStaticRoute{
			Name:    target,
			Target:  target,
			Source:  "kernel",
			Kind:    kind,
			Enabled: true,
			Raw:     line,
		}
		for i := 1; i < len(fields); i++ {
			switch fields[i] {
			case "via":
				if i+1 < len(fields) {
					r.Via = fields[i+1]
					i++
				}
			case "dev":
				if i+1 < len(fields) {
					r.Dev = fields[i+1]
					i++
				}
			case "metric":
				if i+1 < len(fields) {
					r.Metric, _ = strconv.Atoi(fields[i+1])
					i++
				}
			case "table":
				if i+1 < len(fields) {
					r.Table = fields[i+1]
					i++
				}
			case "proto":
				if i+1 < len(fields) {
					r.Proto = fields[i+1]
					i++
				}
			}
		}
		// proto kernel 是接口地址自动生成的直连路由
		if r.Proto == "kernel" && r.Kind != "default" {
			r.Kind = "connected"
		}
		switch r.Kind {
		case "default":
			r.Name = "默认路由"
		case "connected":
			r.Name = "直连路由"
		default:
			r.Name = r.Target
		}
		out = append(out, r)
	}
	return out
}

package routing

import (
	"context"
	"fmt"
	"log"
	"net"
	"os/exec"
	"strings"
)

// IPv6 双栈分流通道：与 IPv4 通道（manager.go）同构，但使用独立的
// ipset 集合（family inet6，命名加 _v6 后缀——ipset 集合名全局唯一，不能与 v4 复用）、
// ip6tables 与 ip -6 rule。仅当 RoutingConfig.EnableV6 为 true 时启用。
//
// 已知限制：运营商 IP 段（metowolf/iplist）与游戏规则库（SSTap-Rule）目前只有 IPv4，
// 对应 v6 集合建空，可结合 dnsmasq 域名分流或用户自定义 IPv6 段使用。

// v6set 返回 IPv6 集合名（v4 集合名 + _v6 后缀）。
func v6set(name string) string { return name + "_v6" }

// isIPv6Addr 判断字符串是否为 IPv6 地址/CIDR（IPv6 必含冒号）。
func isIPv6Addr(s string) bool { return strings.Contains(s, ":") }

// cidrV6 把裸 IPv6 地址规范为 /128 形式（ipset hash:net 需要带掩码）。
func cidrV6(ip string) string {
	if strings.Contains(ip, "/") {
		return ip
	}
	if parsed := net.ParseIP(ip); parsed != nil {
		return parsed.String() + "/128"
	}
	return ip
}

// createIPSetsV6 创建 IPv6 镜像 ipset 集合（family inet6，hash:net）。
func (m *Manager) createIPSetsV6() error {
	for wan := range m.wanTable {
		setName := v6set(fmt.Sprintf("wan_%s", wan))
		if err := m.runCmd("ipset", "create", setName, "hash:net", "family", "inet6", "-exist"); err != nil {
			return fmt.Errorf("创建 v6 ipset %s 失败: %w", setName, err)
		}
	}
	if m.config.Proxy.Enabled {
		if err := m.runCmd("ipset", "create", v6set(proxySetName), "hash:net", "family", "inet6", "-exist"); err != nil {
			return fmt.Errorf("创建 v6 ipset %s 失败: %w", v6set(proxySetName), err)
		}
		m.runCmd("ipset", "flush", v6set(proxySetName))
	}
	// 运营商 v6 集合：数据源暂为 IPv4，建空集合（可被 dnsmasq 域名分流或手动段填充）
	for _, name := range []string{"isp_telecom", "isp_unicom", "isp_mobile"} {
		setName := v6set(name)
		if err := m.runCmd("ipset", "create", setName, "hash:net", "family", "inet6", "-exist"); err != nil {
			return fmt.Errorf("创建 v6 ipset %s 失败: %w", setName, err)
		}
		m.runCmd("ipset", "flush", setName)
	}
	// 自定义/应用/游戏规则的 v6 集合（仅灌入规则中显式给出的 IPv6 段）
	for _, rule := range m.config.Rules {
		if !rule.Enabled {
			continue
		}
		setName := fmt.Sprintf("rule_%s", sanitizeName(rule.Name))
		if rule.Type == "game" {
			setName = m.gameIPSetName(rule)
		}
		if err := m.runCmd("ipset", "create", v6set(setName), "hash:net", "family", "inet6", "-exist"); err != nil {
			return fmt.Errorf("创建 v6 ipset %s 失败: %w", v6set(setName), err)
		}
		m.runCmd("ipset", "flush", v6set(setName))
		cidrs := rule.IPs
		if rule.Type == "game" {
			if cf, err := m.readGameCIDRs(rule.Game); err == nil {
				cidrs = cf
			}
		}
		for _, c := range cidrs {
			if isIPv6Addr(c) {
				m.runCmd("ipset", "add", v6set(setName), cidrV6(c), "-exist")
			}
		}
	}
	return nil
}

// setupIPTablesV6 配置 IPv6 版本的自定义链与 MARK 规则（镜像 v4 逻辑）。
func (m *Manager) setupIPTablesV6() error {
	m.runCmd("ip6tables", "-t", "mangle", "-N", "WAN_MANAGER6")
	m.runCmd("ip6tables", "-t", "mangle", "-F", "WAN_MANAGER6")
	m.runCmd("ip6tables", "-t", "mangle", "-I", "PREROUTING", "-j", "WAN_MANAGER6")

	// 代理节点 v6（链首，第一优先级）
	if m.config.Proxy.Enabled {
		if tableNum := m.wanTable[m.config.Proxy.WAN]; tableNum != 0 {
			cmd := fmt.Sprintf("ip6tables -t mangle -I WAN_MANAGER6 -m set --match-set %s dst -j MARK --set-mark %d", v6set(proxySetName), tableNum)
			if err := m.runCmd("sh", "-c", cmd); err != nil {
				log.Printf("添加 v6 代理节点选路规则失败: %v", err)
			}
		}
	}

	// 规则集合
	for _, rule := range m.config.Rules {
		if !rule.Enabled {
			continue
		}
		setName := fmt.Sprintf("rule_%s", sanitizeName(rule.Name))
		if rule.Type == "game" {
			setName = m.gameIPSetName(rule)
		}
		tableNum := m.wanTable[rule.WAN]
		if tableNum == 0 {
			continue
		}
		cmd := fmt.Sprintf("ip6tables -t mangle -A WAN_MANAGER6 -m set --match-set %s dst -j MARK --set-mark %d", v6set(setName), tableNum)
		if err := m.runCmd("sh", "-c", cmd); err != nil {
			log.Printf("添加 v6 规则失败: %v", err)
		}
	}

	// 运营商 v6 分流（集合建空，若被 dnsmasq/手动填充则生效）
	if m.config.ISP.Enabled {
		ispSets := map[string]string{
			"isp_telecom": opTelecom,
			"isp_unicom":  opUnicom,
			"isp_mobile":  opMobile,
		}
		for setName, op := range ispSets {
			wan, ok := m.ispWAN[op]
			if !ok {
				continue
			}
			tableNum := m.wanTable[wan]
			if tableNum == 0 {
				continue
			}
			cmd := fmt.Sprintf("ip6tables -t mangle -A WAN_MANAGER6 -m set --match-set %s dst -j MARK --set-mark %d", v6set(setName), tableNum)
			if err := m.runCmd("sh", "-c", cmd); err != nil {
				log.Printf("添加 v6 运营商分流规则失败: %v", err)
			}
		}
	}
	return nil
}

// setupIPRulesV6 配置 IPv6 的 fwmark 路由规则与默认路由。
func (m *Manager) setupIPRulesV6() error {
	for wan, tableNum := range m.wanTable {
		cmd := fmt.Sprintf("ip -6 rule add fwmark %d table %d", tableNum, tableNum)
		if err := m.runCmd("sh", "-c", cmd); err != nil {
			log.Printf("添加 v6 ip rule 失败: %v", err)
		}
		if gateway := m.getWANGateway6(wan); gateway != "" {
			iface := m.wanInterface[wan]
			cmd = fmt.Sprintf("ip -6 route add default via %s dev %s table %d", gateway, iface, tableNum)
			if err := m.runCmd("sh", "-c", cmd); err != nil {
				log.Printf("配置 v6 路由表失败: %v", err)
			}
		}
	}
	return nil
}

// getWANGateway6 获取 WAN 口的 IPv6 默认网关。
func (m *Manager) getWANGateway6(wan string) string {
	iface := m.wanInterface[wan]
	if iface == "" {
		iface = wan
	}
	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", "-6", "route", "show", "dev", iface).Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "default via") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				return fields[2]
			}
		}
	}
	return ""
}

// cleanupV6 清理 IPv6 通道（ip -6 rule / ip6tables / v6 ipset）。
func (m *Manager) cleanupV6() {
	for _, tableNum := range m.wanTable {
		m.runCmd("sh", "-c", fmt.Sprintf("ip -6 rule del fwmark %d table %d 2>/dev/null", tableNum, tableNum))
		m.runCmd("sh", "-c", fmt.Sprintf("ip -6 route flush table %d 2>/dev/null", tableNum))
	}
	m.runCmd("ip6tables", "-t", "mangle", "-D", "PREROUTING", "-j", "WAN_MANAGER6")
	m.runCmd("ip6tables", "-t", "mangle", "-F", "WAN_MANAGER6")
	m.runCmd("ip6tables", "-t", "mangle", "-X", "WAN_MANAGER6")
	for wan := range m.wanTable {
		m.runCmd("ipset", "destroy", v6set(fmt.Sprintf("wan_%s", wan)))
	}
	m.runCmd("ipset", "destroy", v6set(proxySetName))
	for _, name := range []string{"isp_telecom", "isp_unicom", "isp_mobile"} {
		m.runCmd("ipset", "destroy", v6set(name))
	}
	for _, rule := range m.config.Rules {
		if rule.Type == "game" {
			m.runCmd("ipset", "destroy", v6set(m.gameIPSetName(rule)))
			continue
		}
		m.runCmd("ipset", "destroy", v6set(fmt.Sprintf("rule_%s", sanitizeName(rule.Name))))
	}
}

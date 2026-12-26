package routing

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wooo0/wan-manager/internal/openvpn"
)

const routingTestOvpn = `client
dev tun
proto udp
remote 203.0.113.10 1194
<key>
DUMMY-KEY
</key>
`

func buildVPNTestManager(t *testing.T, vpnCfg openvpn.Config) *Manager {
	t.Helper()
	if vpnCfg.DataDir == "" {
		vpnCfg.DataDir = t.TempDir()
	}
	cfg := &RoutingConfig{
		Enabled: false, // 策略路由关闭时 OpenVPN 仍应生效
		OpenVPN: vpnCfg,
	}
	m := NewManager(cfg, []string{"wan1", "wan2"})
	m.noSysTools = true
	return m
}

func joinedCmds(m *Manager) string {
	m.cmdsMu.Lock()
	defer m.cmdsMu.Unlock()
	return strings.Join(m.cmds, "\n")
}

func clearCmds(m *Manager) {
	m.cmdsMu.Lock()
	m.cmds = nil
	m.cmdsMu.Unlock()
}

func TestOpenVPNRulesAppliedWhenRoutingDisabled(t *testing.T) {
	vpnCfg := openvpn.DefaultConfig()
	vpnCfg.Enabled = true
	vpnCfg.Mode = openvpn.ModeSplit
	vpnCfg.BlockIPv6 = true
	vpnCfg.Rules = []openvpn.Rule{{
		Name:    "设备走VPN",
		Enabled: true,
		Devices: []string{"aa:bb:cc:dd:ee:ff"},
		SrcIPs:  []string{"192.168.1.100"},
		DstIPs:  []string{"198.51.100.0/24"},
		Domains: []string{"example.com"},
	}}
	m := buildVPNTestManager(t, vpnCfg)
	if err := m.Start(); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	defer m.Stop()

	cmds := joinedCmds(m)
	for _, want := range []string{
		"ipset create vpn_src_mac hash:mac -exist",
		"ipset add vpn_src_mac AA:BB:CC:DD:EE:FF -exist",
		"ipset create vpn_src_ip hash:net -exist",
		"ipset add vpn_src_ip 192.168.1.100/32 -exist",
		"ipset create vpn_dst hash:net -exist",
		"ipset add vpn_dst 198.51.100.0/24 -exist",
		"iptables -t mangle -N WAN_MANAGER_VPN",
		"iptables -t mangle -I PREROUTING 1 -j WAN_MANAGER_VPN",
		"--match-set vpn_src_mac src -j MARK --set-mark 16384",
		"--match-set vpn_src_ip src -j MARK --set-mark 16384",
		"--match-set vpn_dst dst -j MARK --set-mark 16384",
		"iptables -t mangle -A WAN_MANAGER_VPN -m mark --mark 0x4000/0x4000 -j ACCEPT",
		"ip rule add fwmark 16384 table 102",
		"ip route replace unreachable default table 102",
	} {
		if !strings.Contains(cmds, want) {
			t.Errorf("缺少命令 %q\n实际命令:\n%s", want, cmds)
		}
	}
	if strings.Contains(cmds, "WAN_MANAGER") && strings.Contains(cmds, "iptables -t mangle -N WAN_MANAGER\n") {
		t.Errorf("策略路由关闭时不应创建 WAN_MANAGER 主链")
	}
}

func TestOpenVPNGlobalModeAndBlockIPv6(t *testing.T) {
	vpnCfg := openvpn.DefaultConfig()
	vpnCfg.Enabled = true
	vpnCfg.Mode = openvpn.ModeGlobal
	vpnCfg.BlockIPv6 = true
	vpnCfg.LanInterface = "br-lan"
	m := buildVPNTestManager(t, vpnCfg)
	m.mu.Lock()
	m.applyVPNLocked()
	connectedBefore := joinedCmds(m)
	m.mu.Unlock()

	if !strings.Contains(connectedBefore, "iptables -t mangle -A WAN_MANAGER_VPN -i br-lan -j MARK --set-mark 16384") {
		t.Errorf("全局模式缺少整口 MARK 规则:\n%s", connectedBefore)
	}
	if strings.Contains(connectedBefore, "--match-set vpn_src_mac") {
		t.Errorf("全局模式不应添加按集合匹配的规则")
	}

	// 模拟已连接 tun0
	clearCmds(m)
	m.mu.Lock()
	m.reconcileVPNLockedWithState(true, "tun0")
	cmds := joinedCmds(m)
	m.mu.Unlock()
	for _, want := range []string{
		"ip route replace default dev tun0 table 102",
		"iptables -t nat -A POSTROUTING -o tun0 -j MASQUERADE",
		"iptables -I FORWARD -i br-lan -o tun0 -j ACCEPT",
		"iptables -I FORWARD -i tun0 -o br-lan -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT",
		"iptables -t mangle -I WAN_MANAGER_VPN 1 -i tun0 -j ACCEPT",
		"ip6tables -I FORWARD -i br-lan -j DROP",
	} {
		if !strings.Contains(cmds, want) {
			t.Errorf("连接后缺少命令 %q\n实际命令:\n%s", want, cmds)
		}
	}

	// 重复协调应幂等（不重复加规则）
	clearCmds(m)
	m.mu.Lock()
	m.reconcileVPNLockedWithState(true, "tun0")
	idem := joinedCmds(m)
	m.mu.Unlock()
	if strings.Contains(idem, "POSTROUTING") || strings.Contains(idem, "ip route replace default") {
		t.Errorf("状态未变化时不应重复下发规则:\n%s", idem)
	}

	// 断开：删除 tun 规则、恢复 unreachable 并解除 IPv6 阻断
	clearCmds(m)
	m.mu.Lock()
	m.reconcileVPNLockedWithState(false, "")
	disc := joinedCmds(m)
	m.mu.Unlock()
	for _, want := range []string{
		"iptables -t nat -D POSTROUTING -o tun0 -j MASQUERADE",
		"iptables -D FORWARD -i br-lan -o tun0 -j ACCEPT",
		"iptables -t mangle -D WAN_MANAGER_VPN -i tun0 -j ACCEPT",
		"ip route replace unreachable default table 102",
		"ip6tables -D FORWARD -i br-lan -j DROP",
	} {
		if !strings.Contains(disc, want) {
			t.Errorf("断开后缺少命令 %q\n实际命令:\n%s", want, disc)
		}
	}
}

func TestOpenVPNStopCleansRules(t *testing.T) {
	vpnCfg := openvpn.DefaultConfig()
	vpnCfg.Enabled = true
	vpnCfg.Rules = []openvpn.Rule{{Name: "r", Enabled: true, DstIPs: []string{"198.51.100.1"}}}
	m := buildVPNTestManager(t, vpnCfg)
	if err := m.Start(); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	clearCmds(m)
	if err := m.Stop(); err != nil {
		t.Fatalf("Stop 失败: %v", err)
	}
	cmds := joinedCmds(m)
	for _, want := range []string{
		"iptables -t mangle -D PREROUTING -j WAN_MANAGER_VPN",
		"iptables -t mangle -X WAN_MANAGER_VPN",
		"ipset destroy vpn_src_mac",
		"ipset destroy vpn_src_ip",
		"ipset destroy vpn_dst",
		"ip rule del fwmark 16384 table 102",
		"ip route flush table 102",
	} {
		if !strings.Contains(cmds, want) {
			t.Errorf("Stop 缺少清理命令 %q\n实际命令:\n%s", want, cmds)
		}
	}
}

func TestOpenVPNDomainDNSMasq(t *testing.T) {
	dir := t.TempDir()
	vpnCfg := openvpn.DefaultConfig()
	vpnCfg.Enabled = true
	vpnCfg.Rules = []openvpn.Rule{
		{Name: "active", Enabled: true, Domains: []string{"example.com", "example.org"}},
		{Name: "disabled", Enabled: false, Domains: []string{"off.example"}},
	}
	cfg := &RoutingConfig{
		Enabled:    false,
		DNSMasqDir: dir,
		OpenVPN:    vpnCfg,
	}
	m := NewManager(cfg, []string{"wan1", "wan2"})
	m.noSysTools = true

	lines := m.dnsmasqDomainConfs()
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "ipset=/example.com/vpn_dst") || !strings.Contains(joined, "ipset=/example.org/vpn_dst") {
		t.Errorf("缺少 VPN 域名 dnsmasq 配置: %v", lines)
	}
	if strings.Contains(joined, "off.example") {
		t.Errorf("禁用规则域名不应写入: %v", lines)
	}

	if err := m.writeDNSMasqConf(); err != nil {
		t.Fatalf("writeDNSMasqConf 失败: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "wan-manager.conf"))
	if err != nil {
		t.Fatalf("读取 dnsmasq 配置失败: %v", err)
	}
	if !strings.Contains(string(b), "ipset=/example.com/vpn_dst") {
		t.Errorf("dnsmasq 配置文件内容不符:\n%s", string(b))
	}
}

func TestOpenVPNDomainOnlyRuleMarksDstSet(t *testing.T) {
	// 仅填写目标域名的规则：dnsmasq 会把解析结果灌入 vpn_dst，
	// 即使没有目标 IP/CIDR 也必须下发匹配 vpn_dst 的 MARK 规则
	vpnCfg := openvpn.DefaultConfig()
	vpnCfg.Enabled = true
	vpnCfg.Mode = openvpn.ModeSplit
	vpnCfg.Rules = []openvpn.Rule{{Name: "cddyjy.com", Enabled: true, Domains: []string{"cddyjy.com"}}}
	m := buildVPNTestManager(t, vpnCfg)
	m.mu.Lock()
	m.applyVPNLocked()
	cmds := joinedCmds(m)
	m.mu.Unlock()
	want := "--match-set vpn_dst dst -j MARK --set-mark 16384"
	if !strings.Contains(cmds, want) {
		t.Errorf("纯域名规则缺少目标集合 MARK 规则 %q\n实际命令:\n%s", want, cmds)
	}

	// 规则被禁用时不应下发
	disabledCfg := openvpn.DefaultConfig()
	disabledCfg.Enabled = true
	disabledCfg.Mode = openvpn.ModeSplit
	disabledCfg.Rules = []openvpn.Rule{{Name: "off", Enabled: false, Domains: []string{"off.example"}}}
	m2 := buildVPNTestManager(t, disabledCfg)
	m2.mu.Lock()
	m2.applyVPNLocked()
	cmds2 := joinedCmds(m2)
	m2.mu.Unlock()
	if strings.Contains(cmds2, want) {
		t.Errorf("禁用的域名规则不应下发 MARK 规则:\n%s", cmds2)
	}
}

func TestOpenVPNActiveDomainResolutionAddsIPs(t *testing.T) {
	vpnCfg := openvpn.DefaultConfig()
	vpnCfg.Enabled = true
	vpnCfg.Mode = openvpn.ModeSplit
	vpnCfg.Rules = []openvpn.Rule{
		{Name: "dify", Enabled: true, Domains: []string{"dify.cddyjy.com", "dify.cddyjy.com"}},
		{Name: "off", Enabled: false, Domains: []string{"off.example"}},
	}
	m := buildVPNTestManager(t, vpnCfg)
	var queried []string
	resolvedIP := "221.237.111.43"
	m.vpnLookupHost = func(_ context.Context, host string) ([]string, error) {
		queried = append(queried, host)
		return []string{resolvedIP, "2001:db8::1"}, nil
	}
	m.mu.Lock()
	m.applyVPNLocked()
	cmds := joinedCmds(m)
	m.mu.Unlock()

	if len(queried) != 1 || queried[0] != "dify.cddyjy.com" {
		t.Fatalf("应只主动解析启用规则中的域名一次（去重、跳过禁用），实际查询: %v", queried)
	}
	if !strings.Contains(cmds, "ipset add vpn_dst 221.237.111.43 -exist") {
		t.Errorf("主动解析的 IPv4 未写入 vpn_dst:\n%s", cmds)
	}
	if strings.Contains(cmds, "2001:db8::1") {
		t.Errorf("IPv6 地址不应写入 IPv4 vpn_dst:\n%s", cmds)
	}

	// 间隔内巡检不应重复解析
	m.mu.Lock()
	m.reconcileVPNLockedWithState(false, "")
	m.mu.Unlock()
	if len(queried) != 1 {
		t.Errorf("解析间隔内不应重复解析，实际查询次数: %d", len(queried))
	}

	// 到期后刷新可拿到新 IP
	resolvedIP = "221.237.111.44"
	m.mu.Lock()
	m.reconcileVPNLockedWithState(false, "")
	m.mu.Unlock()
	if len(queried) != 1 {
		t.Fatalf("未到刷新间隔不应解析")
	}
	m.mu.Lock()
	m.vpnDomainLastResolve = time.Time{}
	m.reconcileVPNLockedWithState(false, "")
	cmds = joinedCmds(m)
	m.mu.Unlock()
	if len(queried) != 2 {
		t.Errorf("到期后应重新解析，实际查询次数: %d", len(queried))
	}
	if !strings.Contains(cmds, "ipset add vpn_dst 221.237.111.44 -exist") {
		t.Errorf("刷新后的新 IP 未写入 vpn_dst:\n%s", cmds)
	}
}

func TestOpenVPNConfigRoundTripAndCopy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "routing.toml")
	cfg := DefaultRoutingConfig()
	cfg.OpenVPN = openvpn.Config{
		Enabled:      true,
		Mode:         openvpn.ModeSplit,
		BindWAN:      "wan2",
		LanInterface: "br-lan",
		BlockIPv6:    true,
		Table:        103,
		Rules: []openvpn.Rule{{
			Name:    "规则A",
			Enabled: true,
			Devices: []string{"AA:BB:CC:DD:EE:FF"},
			SrcIPs:  []string{"192.168.1.2/32"},
			DstIPs:  []string{"203.0.113.0/24"},
			Domains: []string{"example.com"},
		}},
	}
	cfg.OpenVPN.Normalize()
	if err := SaveRoutingConfig(path, cfg); err != nil {
		t.Fatalf("保存路由配置失败: %v", err)
	}
	loaded, err := LoadRoutingConfig(path)
	if err != nil {
		t.Fatalf("加载路由配置失败: %v", err)
	}
	ov := loaded.OpenVPN
	if !ov.Enabled || ov.Mode != openvpn.ModeSplit || ov.BindWAN != "wan2" || !ov.BlockIPv6 || ov.Table != 103 {
		t.Errorf("OpenVPN 基础字段 round-trip 失败: %+v", ov)
	}
	if len(ov.Rules) != 1 || ov.Rules[0].Name != "规则A" || len(ov.Rules[0].Devices) != 1 || ov.Rules[0].Devices[0] != "AA:BB:CC:DD:EE:FF" {
		t.Errorf("OpenVPN 规则 round-trip 失败: %+v", ov.Rules)
	}

	// GetConfigCopy 深拷贝：修改副本不应影响原配置
	m := NewManager(loaded, []string{"wan1", "wan2"})
	cp := m.GetConfigCopy()
	cp.OpenVPN.Rules[0].Name = "改名字"
	cp.OpenVPN.Rules[0].Devices[0] = "00:00:00:00:00:00"
	cp.OpenVPN.Enabled = false
	orig := m.GetConfig()
	if orig.OpenVPN.Rules[0].Name != "规则A" || orig.OpenVPN.Rules[0].Devices[0] != "AA:BB:CC:DD:EE:FF" || !orig.OpenVPN.Enabled {
		t.Errorf("GetConfigCopy 未深拷贝 OpenVPN 配置")
	}
}

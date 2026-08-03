package routing

import (
	"strings"
	"testing"
)

// buildTestManager 构造启用了 v4+v6+域名规则+代理的测试管理器（mock 模式记录命令）。
func buildTestManager(t *testing.T) *Manager {
	t.Helper()
	cfg := &RoutingConfig{
		Enabled:     true,
		DefaultWAN:  "wan1",
		BalanceMode: "balanced",
		ISP: ISPConfig{
			Enabled:    true,
			WANMapping: map[string]string{"wan1": "telecom", "wan2": "unicom"},
			Telecom:    []string{"1.0.1.0/24"},
			Unicom:     []string{"1.0.8.0/21"},
		},
		Proxy: ProxyConfig{
			Enabled:    true,
			ConfigPath: "/nonexistent/clash-config.yaml", // 解析失败不致命，仍会走其余流程
			WAN:        "wan2",
		},
		Rules: []Rule{
			{Name: "视频分流", Enabled: true, WAN: "wan2", Type: "custom", IPs: []string{"10.0.0.0/8"}, Domains: []string{"bilibili.com"}},
			{Name: "game-test", Enabled: true, WAN: "wan1", Type: "custom", IPs: []string{"2001:db8::/32"}},
		},
		EnableV6: true,
	}
	m := NewManager(cfg, []string{"wan1", "wan2"})
	return m
}

func TestManagerStart_GeneratesCommands(t *testing.T) {
	m := buildTestManager(t)
	if err := m.Start(); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	m.cmdsMu.Lock()
	cmds := append([]string(nil), m.cmds...)
	m.cmdsMu.Unlock()

	joined := strings.Join(cmds, "\n")

	// v4 通道：ipset 集合、iptables 链、ip rule
	for _, want := range []string{
		"ipset create wan_wan1 hash:net -exist",
		"ipset create isp_telecom hash:net -exist",
		"iptables -t mangle -N WAN_MANAGER",
		"iptables -t mangle -I PREROUTING -j WAN_MANAGER",
		"iptables -t mangle -I OUTPUT -j WAN_MANAGER", // 本地流量（ShellClash 节点连接）也要选路
		"ip rule add fwmark 100 table 100",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("缺少命令 %q\n实际命令:\n%s", want, joined)
		}
	}

	// v6 通道：v6 集合、ip6tables、ip -6 rule
	for _, want := range []string{
		"ipset create wan_wan1_v6 hash:net family inet6 -exist",
		"ip6tables -t mangle -N WAN_MANAGER6",
		"ip -6 rule add fwmark 100 table 100",
		"ipset add rule_game_test_v6 2001:db8::/32 -exist",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("缺少 v6 命令 %q\n实际命令:\n%s", want, joined)
		}
	}

	// 域名规则：iptables 打 mark（集合 rule_视频分流 清洗后）
	if !strings.Contains(joined, "iptables -t mangle -A WAN_MANAGER -m set --match-set rule_") {
		t.Errorf("缺少域名规则 iptables 命令\n实际命令:\n%s", joined)
	}

	// 代理节点规则插链首（-I）
	if !strings.Contains(joined, "iptables -t mangle -I WAN_MANAGER -m set --match-set proxy_nodes dst -j MARK --set-mark 101") {
		t.Errorf("缺少代理节点链首规则\n实际命令:\n%s", joined)
	}
}

func TestManagerStart_DisabledV6_NoV6Commands(t *testing.T) {
	m := buildTestManager(t)
	m.mu.Lock()
	m.config.EnableV6 = false
	m.mu.Unlock()
	if err := m.Start(); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	m.cmdsMu.Lock()
	joined := strings.Join(m.cmds, "\n")
	m.cmdsMu.Unlock()
	if strings.Contains(joined, "ip6tables") || strings.Contains(joined, "ip -6") {
		t.Errorf("未启用 IPv6 时不应生成 v6 命令:\n%s", joined)
	}
}

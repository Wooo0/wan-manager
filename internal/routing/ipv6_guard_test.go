package routing

import (
	"strings"
	"testing"
)

// TestV6Guard_MockModeAllCapable Mock 模式下（无系统工具），所有 WAN 视为具备 v6，
// 保证测试/开发环境与旧行为一致（v6 命令照常生成）。
func TestV6Guard_MockModeAllCapable(t *testing.T) {
	m := NewManager(DefaultRoutingConfig(), []string{"wan1", "wan2"})
	if !m.noSysTools {
		t.Skip("需要 Mock 环境")
	}
	if !m.detectV6CapableWANs() {
		t.Fatal("Mock 模式应返回至少一个 v6 出口")
	}
	for _, wan := range []string{"wan1", "wan2"} {
		if !m.wanHasV6(wan) {
			t.Errorf("Mock 模式 WAN %s 应视为具备 v6", wan)
		}
	}
}

// TestV6Guard_SkipsNoV6WAN 防护核心：当某 WAN 无 v6 出口时，
// setupIPTablesV6 不生成指向它的 mark 规则，setupIPRulesV6 不生成它的 ip -6 rule。
// 通过直接注入 v6WANs 状态模拟"wan2 无 v6"（绕开真实 ip 命令探测）。
func TestV6Guard_SkipsNoV6WAN(t *testing.T) {
	m := NewManager(DefaultRoutingConfig(), []string{"wan1", "wan2"})
	m.SetWANInterfaces(map[string]string{"wan1": "pppoe-wan", "wan2": "pppoe-wan_2"})

	// 手动注入 v6 能力：wan1 有、wan2 无
	m.healthMu.Lock()
	m.v6WANs = map[string]bool{"wan1": true, "wan2": false}
	m.healthMu.Unlock()

	// 配置：一条规则指向 wan2（无 v6 的 WAN）
	cfg := DefaultRoutingConfig()
	cfg.EnableV6 = true
	cfg.Rules = []Rule{
		{Name: "v6-only-rule", Enabled: true, WAN: "wan2", Type: "custom", IPs: []string{"2001:db8::/32"}},
	}
	m.config = cfg

	if err := m.setupIPTablesV6(); err != nil {
		t.Fatalf("setupIPTablesV6 失败: %v", err)
	}
	if err := m.setupIPRulesV6(); err != nil {
		t.Fatalf("setupIPRulesV6 失败: %v", err)
	}

	m.cmdsMu.Lock()
	joined := strings.Join(m.cmds, "\n")
	m.cmdsMu.Unlock()

	// 指向 wan2 的 v6 mark 规则不应生成
	if strings.Contains(joined, "WAN_MANAGER6 -m set --match-set rule_v6-only-rule_v6 dst -j MARK --set-mark 101") {
		t.Errorf("不应生成指向无 v6 WAN(wan2) 的 mark 规则:\n%s", joined)
	}
	// wan2 的 ip -6 rule 不应生成
	if strings.Contains(joined, "ip -6 rule add fwmark 101 table 101") {
		t.Errorf("不应为无 v6 WAN(wan2) 生成 ip -6 rule:\n%s", joined)
	}
	// wan1 的 v6 通道正常
	if !strings.Contains(joined, "ip6tables -t mangle -N WAN_MANAGER6") {
		t.Errorf("WAN_MANAGER6 链应照常创建:\n%s", joined)
	}
}

// TestV6Guard_AllNoV6 v6 集合创建与链创建应保留，但 rule 与 mark 均跳过。
func TestV6Guard_AllNoV6(t *testing.T) {
	m := NewManager(DefaultRoutingConfig(), []string{"wan1", "wan2"})
	m.healthMu.Lock()
	m.v6WANs = map[string]bool{"wan1": false, "wan2": false}
	m.healthMu.Unlock()

	cfg := DefaultRoutingConfig()
	cfg.EnableV6 = true
	m.config = cfg

	if err := m.setupIPTablesV6(); err != nil {
		t.Fatalf("setupIPTablesV6 失败: %v", err)
	}
	if err := m.setupIPRulesV6(); err != nil {
		t.Fatalf("setupIPRulesV6 失败: %v", err)
	}
	m.cmdsMu.Lock()
	joined := strings.Join(m.cmds, "\n")
	m.cmdsMu.Unlock()

	if !strings.Contains(joined, "ip6tables -t mangle -N WAN_MANAGER6") {
		t.Errorf("WAN_MANAGER6 链应创建:\n%s", joined)
	}
	if strings.Contains(joined, "ip -6 rule add") {
		t.Errorf("全部 WAN 无 v6 时不应生成任何 ip -6 rule:\n%s", joined)
	}
}

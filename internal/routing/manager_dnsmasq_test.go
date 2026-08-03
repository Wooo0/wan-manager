package routing

import (
	"strings"
	"testing"
)

func TestDNSMasqDomainConfs(t *testing.T) {
	m := NewManager(&RoutingConfig{
		Enabled: true,
		Rules: []Rule{
			{Name: "Netflix", Enabled: true, WAN: "wan2", Type: "custom", Domains: []string{"netflix.com", "nflxvideo.net"}},
			{Name: "disabled-rule", Enabled: false, WAN: "wan1", Type: "custom", Domains: []string{"x.example"}},
			{Name: "unknown-wan", Enabled: true, WAN: "wan9", Type: "custom", Domains: []string{"y.example"}},
		},
	}, []string{"wan1", "wan2"})

	lines := m.dnsmasqDomainConfs()
	if len(lines) != 2 {
		t.Fatalf("期望 2 条 dnsmasq 指令（禁用规则与未知 WAN 应跳过），得到 %d: %v", len(lines), lines)
	}
	want := []string{"ipset=/netflix.com/rule_netflix", "ipset=/nflxvideo.net/rule_netflix"}
	for _, w := range want {
		found := false
		for _, l := range lines {
			if l == w {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("缺少指令 %q，实际: %v", w, lines)
		}
	}
}

func TestDNSMasqDomainConfs_Empty(t *testing.T) {
	m := NewManager(&RoutingConfig{Rules: []Rule{}}, []string{"wan1"})
	if lines := m.dnsmasqDomainConfs(); len(lines) != 0 {
		t.Fatalf("无域名规则时应为空，得到: %v", lines)
	}
}

func TestDNSMasqDomainConfs_Sanitize(t *testing.T) {
	// 规则名含空格/大写/中文时集合名应被清洗为合法 ipset 名
	m := NewManager(&RoutingConfig{
		Rules: []Rule{
			{Name: "视频 分流-1", Enabled: true, WAN: "wan1", Type: "custom", Domains: []string{"bilibili.com"}},
		},
	}, []string{"wan1"})
	lines := m.dnsmasqDomainConfs()
	if len(lines) != 1 {
		t.Fatalf("期望 1 条指令: %v", lines)
	}
	if !strings.HasPrefix(lines[0], "ipset=/bilibili.com/rule_") {
		t.Errorf("集合名未清洗或前缀错误: %s", lines[0])
	}
	// 清洗后应只含小写字母数字下划线
	setName := strings.TrimPrefix(lines[0], "ipset=/bilibili.com/")
	for _, c := range setName {
		if !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') && c != '_' {
			t.Errorf("集合名含非法字符 %q: %s", c, setName)
		}
	}
}

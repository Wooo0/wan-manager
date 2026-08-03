package routing

import (
	"strings"
	"testing"
)

func TestCheckRuleConflicts_DuplicateName(t *testing.T) {
	rules := []Rule{
		{Name: "游戏", Enabled: true, WAN: "wan1"},
		{Name: "游戏", Enabled: true, WAN: "wan2"},
	}
	cs := CheckRuleConflicts(rules)
	if len(cs) != 1 || cs[0].Type != "duplicate_name" {
		t.Fatalf("期望 1 个同名冲突，得到: %+v", cs)
	}
}

func TestCheckRuleConflicts_DuplicateIP(t *testing.T) {
	rules := []Rule{
		{Name: "A", Enabled: true, WAN: "wan1", IPs: []string{"1.2.3.4", "1.2.3.4"}},
	}
	cs := CheckRuleConflicts(rules)
	found := false
	for _, c := range cs {
		if c.Type == "duplicate_ip" {
			found = true
		}
	}
	if !found {
		t.Fatalf("期望检测到重复 IP，得到: %+v", cs)
	}
}

func TestCheckRuleConflicts_CIDROverlap(t *testing.T) {
	// 同 WAN：包含关系 → warning（冗余）
	rules := []Rule{
		{Name: "大段", Enabled: true, WAN: "wan1", IPs: []string{"10.0.0.0/8"}},
		{Name: "小段", Enabled: true, WAN: "wan1", IPs: []string{"10.1.2.0/24"}},
	}
	cs := CheckRuleConflicts(rules)
	if len(cs) != 1 || cs[0].Type != "cidr_overlap" {
		t.Fatalf("同 WAN 覆盖应报 cidr_overlap，得到: %+v", cs)
	}

	// 不同 WAN → cross_wan
	rules[1].WAN = "wan2"
	cs = CheckRuleConflicts(rules)
	if len(cs) != 1 || cs[0].Type != "cross_wan" {
		t.Fatalf("跨 WAN 覆盖应报 cross_wan，得到: %+v", cs)
	}
}

func TestCheckRuleConflicts_NoFalsePositive(t *testing.T) {
	// 不相干网段不误报
	rules := []Rule{
		{Name: "A", Enabled: true, WAN: "wan1", IPs: []string{"1.2.3.0/24"}},
		{Name: "B", Enabled: true, WAN: "wan2", IPs: []string{"8.8.8.0/24"}},
		{Name: "C", Enabled: true, WAN: "wan1", IPs: []string{"2001:db8::/32"}},
	}
	if cs := CheckRuleConflicts(rules); len(cs) != 0 {
		t.Fatalf("不应误报，得到: %+v", cs)
	}
}

func TestCheckRuleConflicts_DisabledSkipped(t *testing.T) {
	rules := []Rule{
		{Name: "游戏", Enabled: true, WAN: "wan1"},
		{Name: "游戏", Enabled: false, WAN: "wan2"}, // 禁用不参与
	}
	if cs := CheckRuleConflicts(rules); len(cs) != 0 {
		t.Fatalf("禁用的同名规则不应报冲突，得到: %+v", cs)
	}
}

func TestParseIPNet(t *testing.T) {
	for _, s := range []string{"1.2.3.4", "1.2.3.0/24", "2001:db8::1", "2001:db8::/32"} {
		n, ok := parseIPNet(s)
		if !ok {
			t.Fatalf("解析失败: %s", s)
		}
		if !strings.Contains(n.String(), "/") {
			t.Errorf("应输出带掩码的网段: %s -> %s", s, n.String())
		}
	}
	if _, ok := parseIPNet("not-an-ip"); ok {
		t.Fatal("非法输入不应解析成功")
	}
}

func TestIPNetCovers(t *testing.T) {
	a, _ := parseIPNet("10.0.0.0/8")
	b, _ := parseIPNet("10.1.2.0/24")
	c, _ := parseIPNet("11.0.0.0/8")
	v6a, _ := parseIPNet("2001:db8::/32")
	if !ipNetCovers(a, b) {
		t.Error("10/8 应覆盖 10.1.2/24")
	}
	if ipNetCovers(b, a) {
		t.Error("小段不应覆盖大段")
	}
	if ipNetCovers(a, c) {
		t.Error("不相关网段不应覆盖")
	}
	if ipNetCovers(a, v6a) {
		t.Error("v4 不应覆盖 v6")
	}
}

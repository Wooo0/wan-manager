package routing

import (
	"strings"
	"testing"
)

func TestNormalizeStaticRoute(t *testing.T) {
	cases := []struct {
		name    string
		in      StaticRoute
		wantErr bool
		want    StaticRoute
	}{
		{
			name: "裸IP补/32且默认名称",
			in:   StaticRoute{Target: " 10.0.0.5 ", Via: "192.168.1.1", Dev: "br-lan", Enabled: true},
			want: StaticRoute{Name: "10.0.0.5/32", Target: "10.0.0.5/32", Via: "192.168.1.1", Dev: "br-lan", Enabled: true},
		},
		{
			name: "CIDR规范化",
			in:   StaticRoute{Name: "net", Target: "192.168.2.7/24", Via: "192.168.1.1"},
			want: StaticRoute{Name: "net", Target: "192.168.2.0/24", Via: "192.168.1.1"},
		},
		{
			name: "仅出接口直连",
			in:   StaticRoute{Name: "direct", Target: "172.16.0.0/12", Dev: "eth1"},
			want: StaticRoute{Name: "direct", Target: "172.16.0.0/12", Dev: "eth1"},
		},
		{
			name: "IPv6网段",
			in:   StaticRoute{Name: "v6", Target: "2001:db8::/32", Via: "fe80::1", Dev: "br-lan"},
			want: StaticRoute{Name: "v6", Target: "2001:db8::/32", Via: "fe80::1", Dev: "br-lan"},
		},
		{name: "缺少目标", in: StaticRoute{Via: "192.168.1.1"}, wantErr: true},
		{name: "非法目标", in: StaticRoute{Target: "not-a-cidr", Via: "192.168.1.1"}, wantErr: true},
		{name: "非法网关", in: StaticRoute{Target: "10.0.0.0/8", Via: "gateway.local"}, wantErr: true},
		{name: "地址族不一致", in: StaticRoute{Target: "10.0.0.0/8", Via: "fd00::1"}, wantErr: true},
		{name: "缺少网关和出接口", in: StaticRoute{Target: "10.0.0.0/8"}, wantErr: true},
		{name: "出接口非法字符", in: StaticRoute{Target: "10.0.0.0/8", Dev: "eth0;rm"}, wantErr: true},
		{name: "负跃点", in: StaticRoute{Target: "10.0.0.0/8", Via: "192.168.1.1", Metric: -1}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.in
			err := NormalizeStaticRoute(&r)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望报错，实际通过: %+v", r)
				}
				return
			}
			if err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			if r != tc.want {
				t.Errorf("规范化结果不符\n期望: %+v\n实际: %+v", tc.want, r)
			}
		})
	}
}

func TestParseNetworkStaticRoutes(t *testing.T) {
	content := `
config interface 'lan'
	option type 'bridge'

config route 'office'
	option interface 'br-lan'
	option target '192.168.2.0'
	option netmask '255.255.255.0'
	option gateway '192.168.1.1'
	option metric '50'

config route
	option target '10.8.0.0/16'
	option gateway '192.168.1.2'

config route 'disabled_one'
	option target '172.16.0.0/12'
	option gateway '192.168.1.3'
	option disabled '1'

config route6 'v6net'
	option target '2001:db8::/32'
	option gateway 'fe80::1'
`
	routes := parseNetworkStaticRoutes(content)
	if len(routes) != 4 {
		t.Fatalf("期望解析出 4 条静态路由，得到 %d: %+v", len(routes), routes)
	}
	first := routes[0]
	if first.Name != "office" || first.Target != "192.168.2.0/24" || first.Via != "192.168.1.1" || first.Dev != "br-lan" || first.Metric != 50 || !first.Enabled {
		t.Errorf("第一条解析不符: %+v", first)
	}
	if routes[1].Target != "10.8.0.0/16" || routes[1].Name != "10.8.0.0/16" {
		t.Errorf("无名称 section 应以目标网段命名: %+v", routes[1])
	}
	if routes[2].Enabled {
		t.Errorf("disabled 路由应标记为未启用: %+v", routes[2])
	}
	if routes[3].Target != "2001:db8::/32" || routes[3].Source != "network6" || routes[3].Kind != "config" {
		t.Errorf("route6 解析不符: %+v", routes[3])
	}
}

func TestParseKernelStaticRoutes(t *testing.T) {
	output := `default via 192.168.1.1 dev eth0 proto static
192.168.1.0/24 dev eth0 proto kernel scope link src 192.168.1.100
10.20.0.0/16 via 192.168.1.2 dev eth0 metric 100
172.16.0.0/12 dev eth0 proto static scope link
local 127.0.0.0/8 dev lo table local proto kernel scope host src 127.0.0.1
`
	routes := parseKernelStaticRoutes(output)
	if len(routes) != 4 {
		t.Fatalf("期望解析出 4 条内核路由（默认/直连/静态），得到 %d: %+v", len(routes), routes)
	}
	if routes[0].Kind != "default" || routes[0].Target != "0.0.0.0/0" || routes[0].Name != "默认路由" || routes[0].Via != "192.168.1.1" || routes[0].Dev != "eth0" {
		t.Errorf("默认路由解析不符: %+v", routes[0])
	}
	if routes[1].Kind != "connected" || routes[1].Target != "192.168.1.0/24" || routes[1].Name != "直连路由" || routes[1].Proto != "kernel" {
		t.Errorf("直连路由解析不符: %+v", routes[1])
	}
	if routes[2].Kind != "static" || routes[2].Target != "10.20.0.0/16" || routes[2].Via != "192.168.1.2" || routes[2].Dev != "eth0" || routes[2].Metric != 100 {
		t.Errorf("静态路由解析不符: %+v", routes[2])
	}
	if routes[3].Kind != "static" || routes[3].Target != "172.16.0.0/12" || routes[3].Proto != "static" || routes[3].Via != "" {
		t.Errorf("静态直连路由解析不符: %+v", routes[3])
	}
}

func TestManagerStaticRoutes_IndependentOfPolicySwitch(t *testing.T) {
	cfg := &RoutingConfig{
		Enabled: false, // 策略路由关闭时静态路由也应生效
		StaticRoutes: []StaticRoute{
			{Name: "office", Target: "192.168.2.0/24", Via: "192.168.1.1", Dev: "br-lan", Metric: 50, Enabled: true},
			{Name: "disabled", Target: "10.8.0.0/16", Via: "192.168.1.2", Enabled: false},
			{Name: "v6net", Target: "2001:db8::/32", Via: "fe80::1", Dev: "br-lan", Enabled: true},
		},
	}
	m := NewManager(cfg, []string{"wan1", "wan2"})
	m.SetWANInterfaces(map[string]string{"wan1": "pppoe-wan", "wan2": "pppoe-wan_2"})
	if err := m.Start(); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}

	joined := strings.Join(m.cmds, "\n")
	for _, want := range []string{
		"ip route replace 192.168.2.0/24 via 192.168.1.1 dev br-lan metric 50",
		"ip -6 route replace 2001:db8::/32 via fe80::1 dev br-lan",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("缺少静态路由命令 %q\n实际命令:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "10.8.0.0/16") {
		t.Errorf("禁用路由不应下发:\n%s", joined)
	}
	if m.IsActive() {
		t.Errorf("策略路由关闭时 active 应为 false")
	}
	if got := m.AppliedStaticRoutes(); len(got) != 2 {
		t.Errorf("期望 2 条已应用静态路由，得到 %d: %+v", len(got), got)
	}

	// Reload 改路由：应清理旧的并应用新的
	next := &RoutingConfig{
		Enabled: false,
		StaticRoutes: []StaticRoute{
			{Name: "office2", Target: "172.16.0.0/12", Via: "192.168.1.3", Dev: "pppoe-wan_2", Enabled: true},
		},
	}
	m.cmdsMu.Lock()
	m.cmds = nil
	m.cmdsMu.Unlock()
	if err := m.Reload(next); err != nil {
		t.Fatalf("Reload 失败: %v", err)
	}
	joined = strings.Join(m.cmds, "\n")
	for _, want := range []string{
		"ip route del 192.168.2.0/24 via 192.168.1.1 dev br-lan metric 50",
		"ip -6 route del 2001:db8::/32 via fe80::1 dev br-lan",
		"ip route replace 172.16.0.0/12 via 192.168.1.3 dev pppoe-wan_2",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("Reload 缺少命令 %q\n实际命令:\n%s", want, joined)
		}
	}

	// Stop 应清理已应用路由
	m.cmdsMu.Lock()
	m.cmds = nil
	m.cmdsMu.Unlock()
	if err := m.Stop(); err != nil {
		t.Fatalf("Stop 失败: %v", err)
	}
	joined = strings.Join(m.cmds, "\n")
	if !strings.Contains(joined, "ip route del 172.16.0.0/12 via 192.168.1.3 dev pppoe-wan_2") {
		t.Errorf("Stop 应清理静态路由，实际命令:\n%s", joined)
	}
	if got := m.AppliedStaticRoutes(); len(got) != 0 {
		t.Errorf("Stop 后不应残留已应用静态路由: %+v", got)
	}
}

func TestManagerWANInterfaces(t *testing.T) {
	m := NewManager(&RoutingConfig{}, []string{"wan1", "wan2"})
	m.SetWANInterfaces(map[string]string{"wan1": "pppoe-wan", "wan2": "pppoe-wan_2"})
	got := m.WANInterfaces()
	if len(got) != 2 || got[0] != "pppoe-wan" || got[1] != "pppoe-wan_2" {
		t.Errorf("WANInterfaces 不符: %v", got)
	}
}

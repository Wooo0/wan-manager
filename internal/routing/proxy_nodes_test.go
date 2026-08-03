package routing

import (
	"context"
	"strings"
	"testing"
)

func TestParseShellClashConfig(t *testing.T) {
	yaml := `mixed-port: 7890
allow-lan: true
proxies:
  - name: "HK-01"
    type: vmess
    server: 1.2.3.4
    port: 443
  - name: "HK-02"
    type: trojan
    server: hk02.example.com
    port: 443
  - name: "JP-01"
    type: ss
    server: 5.6.7.8
    port: 8388
  - name: "JP-01-doc"
    type: ss
    server: 5.6.7.8
    port: 8388
proxy-groups:
  - name: PROXY
    type: select
    proxies: [HK-01]
`
	servers, err := ParseShellClashConfig([]byte(yaml))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	want := []string{"1.2.3.4", "hk02.example.com", "5.6.7.8"}
	if len(servers) != len(want) {
		t.Fatalf("期望 %d 个 server，得到 %d: %v", len(want), len(servers), servers)
	}
	got := map[string]bool{}
	for _, s := range servers {
		got[s] = true
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("缺少 server %q，实际: %v", w, servers)
		}
	}
}

func TestParseShellClashConfig_EmptyProxies(t *testing.T) {
	servers, err := ParseShellClashConfig([]byte("mixed-port: 7890\nproxies: []\n"))
	if err != nil {
		t.Fatalf("空 proxies 解析失败: %v", err)
	}
	if len(servers) != 0 {
		t.Fatalf("期望空列表，得到: %v", servers)
	}
}

func TestParseShellClashConfig_InvalidYAML(t *testing.T) {
	if _, err := ParseShellClashConfig([]byte("proxies: [broken")); err == nil {
		t.Fatal("非法 YAML 应当返回错误")
	}
}

func TestResolveNodeIPs(t *testing.T) {
	// 注入固定 DNS 解析：域名解析出多个 IP（含 IPv6 与重复，应被去重并按族分类）
	fakeLookup := func(ctx context.Context, host string) ([]string, error) {
		switch host {
		case "hk02.example.com":
			return []string{"10.0.0.1", "10.0.0.2", "2001:db8::1", "10.0.0.1"}, nil
		case "fail.example.com":
			return nil, context.DeadlineExceeded
		}
		return nil, nil
	}

	servers := []string{"1.2.3.4", "hk02.example.com", "fail.example.com", "2001:db8::2"}
	v4ips, v6ips, nodes := resolveNodeIPs(servers, fakeLookup)

	// v4：1.2.3.4（IP 直保留）+ 10.0.0.1/10.0.0.2（域名解析去重）
	if len(v4ips) != 3 {
		t.Fatalf("期望 3 个 IPv4，得到: %v", v4ips)
	}
	for _, ip := range v4ips {
		if strings.Contains(ip, ":") {
			t.Errorf("v4 列表不应包含 IPv6: %s", ip)
		}
	}
	// v6：2001:db8::2（直保留）+ 2001:db8::1（域名解析）
	if len(v6ips) != 2 {
		t.Fatalf("期望 2 个 IPv6，得到: %v", v6ips)
	}
	if len(nodes) != len(servers) {
		t.Fatalf("节点信息数量应与输入一致，得到 %d", len(nodes))
	}
	// 解析失败的节点应带 Error
	var failNode *ProxyNodeInfo
	for i := range nodes {
		if nodes[i].Server == "fail.example.com" {
			failNode = &nodes[i]
		}
	}
	if failNode == nil || failNode.Error == "" {
		t.Fatal("解析失败的域名应记录 Error")
	}
}

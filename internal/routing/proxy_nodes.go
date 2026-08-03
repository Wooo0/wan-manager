package routing

import (
	"context"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// proxySetName 代理节点 ipset 集合名（固定，不随用户规则走）。
// 与 setupIPTables 中 WAN_MANAGER 链首插入的规则配套。
const proxySetName = "proxy_nodes"

// ProxyConfig 代理节点固定选路配置（routing.toml 的 [proxy] 段）。
// 从 ShellClash 的 config.yaml 读取节点 server，解析为 IP 后固定走指定 WAN，
// 规则插在 WAN_MANAGER 链首，是第一优先级，覆盖运营商分流与 mwan3 负载均衡。
type ProxyConfig struct {
	Enabled      bool   `toml:"enabled" json:"enabled"`                    // 是否启用代理节点固定选路
	ConfigPath   string `toml:"config_path" json:"config_path"`            // ShellClash config.yaml 路径（如 /etc/ShellClash/config.yaml）
	WAN          string `toml:"wan" json:"wan"`                            // 节点流量固定走的 WAN 名
	SyncInterval int    `toml:"sync_interval" json:"sync_interval"`        // 定时同步间隔（秒）；<=0 仅启动/手动时同步
}

// ProxyNodeInfo 单个节点 server 的解析结果（供 API / 前端展示）。
type ProxyNodeInfo struct {
	Server string   `json:"server"`
	IPs    []string `json:"ips"`
	Error  string   `json:"error,omitempty"`
}

// ProxySyncResult 一次同步的结果。
type ProxySyncResult struct {
	ConfigPath  string          `json:"config_path"`
	ServerCount int             `json:"server_count"` // 配置中出现的节点 server 数（去重后）
	Nodes       []ProxyNodeInfo `json:"nodes"`
	IPCount     int             `json:"ip_count"`   // 解析出的 IPv4 总数（去重）
	V6IPCount   int             `json:"v6_ip_count"` // 解析出的 IPv6 总数（去重）
	SyncedAt    time.Time       `json:"synced_at"`
	Error       string          `json:"error,omitempty"`
}

// shellClashConfig 只解析我们关心的字段（proxies 段的 server）。
type shellClashConfig struct {
	Proxies []struct {
		Name   string `yaml:"name"`
		Server string `yaml:"server"`
		Port   int    `yaml:"port"`
	} `yaml:"proxies"`
}

// ParseShellClashConfig 解析 ShellClash config.yaml，返回去重后的节点 server 列表。
// 节点 server 可能是 IP 也可能是域名（如机场节点 hk01.xxx.com），统一原样返回。
func ParseShellClashConfig(data []byte) ([]string, error) {
	var cfg shellClashConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("解析 ShellClash 配置失败: %w", err)
	}
	seen := make(map[string]bool)
	var servers []string
	for _, p := range cfg.Proxies {
		s := strings.TrimSpace(p.Server)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		servers = append(servers, s)
	}
	return servers, nil
}

// lookupHostFunc 便于测试注入的 DNS 解析函数。
type lookupHostFunc func(ctx context.Context, host string) ([]string, error)

// resolveNodeIPs 把节点 server 列表解析为 IPv4/IPv6 列表（各自去重、排序）。
// server 本身是 IP 的直接保留；是域名的做 DNS 解析（取全部 A/AAAA 记录），
// 单条失败记入该节点的 Error 但不影响其它节点（不致命）。
func resolveNodeIPs(servers []string, lookup lookupHostFunc) (v4, v6 []string, nodes []ProxyNodeInfo) {
	v4Set := make(map[string]bool)
	v6Set := make(map[string]bool)
	nodes = make([]ProxyNodeInfo, 0, len(servers))
	for _, s := range servers {
		info := ProxyNodeInfo{Server: s}
		if ip := net.ParseIP(s); ip != nil {
			if strings.Contains(ip.String(), ":") {
				info.IPs = []string{ip.String()}
			} else {
				info.IPs = []string{ip.String()}
			}
		} else if lookup != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			ips, err := lookup(ctx, s)
			cancel()
			if err != nil {
				info.Error = err.Error()
			} else {
				for _, ip := range ips {
					if parsed := net.ParseIP(ip); parsed != nil {
						info.IPs = append(info.IPs, parsed.String())
					}
				}
			}
		}
		for _, ip := range info.IPs {
			if strings.Contains(ip, ":") {
				v6Set[ip] = true
			} else {
				v4Set[ip] = true
			}
		}
		nodes = append(nodes, info)
	}
	v4 = sortedKeys(v4Set)
	v6 = sortedKeys(v6Set)
	return v4, v6, nodes
}

// sortedKeys 返回 map 键的排序切片。
func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// LoadShellClashServers 读取配置文件并解析出节点 server 列表。
// 文件不存在时返回可读错误（供 API 展示），配置为空时返回空列表。
func LoadShellClashServers(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("ShellClash 配置文件不存在: %s", path)
		}
		return nil, fmt.Errorf("读取 ShellClash 配置失败: %w", err)
	}
	return ParseShellClashConfig(data)
}

package routing

import (
	"fmt"
	"os"

	"github.com/BurntSushi/toml"
	"github.com/Wooo0/wan-manager/internal/openvpn"
)

// RoutingConfig 策略路由配置
type RoutingConfig struct {
	Enabled      bool           `toml:"enabled" json:"enabled"`
	DefaultWAN   string         `toml:"default_wan" json:"default_wan"`
	BalanceMode  string         `toml:"balance_mode" json:"balance_mode"`
	BalanceRatio string         `toml:"balance_ratio" json:"balance_ratio"`
	ISP          ISPConfig      `toml:"isp" json:"isp"`
	Proxy        ProxyConfig    `toml:"proxy" json:"proxy"` // 代理节点固定选路（解析 ShellClash config.yaml）
	Rules        []Rule         `toml:"rules" json:"rules"`
	StaticRoutes []StaticRoute  `toml:"static_routes" json:"static_routes"`       // 自定义静态路由（独立于策略路由开关生效）
	OpenVPN      openvpn.Config `toml:"openvpn" json:"openvpn"`                   // OpenVPN 客户端插件（独立于策略路由开关生效）
	GameRulesDir string         `toml:"game_rules_dir" json:"game_rules_dir"`     // 游戏 .rules 目录；为空时默认 rules/game（相对于二进制）
	DNSMasqDir   string         `toml:"dnsmasq_conf_dir" json:"dnsmasq_conf_dir"` // dnsmasq 配置目录（写 ipset=/域名/集合 片段）；为空则不生成域名规则配置
	EnableV6     bool           `toml:"enable_ipv6" json:"enable_ipv6"`           // 是否启用 IPv6 双栈分流（镜像 ip6tables + ip -6 rule）
	MWAN3Config  *MWAN3Config   `json:"mwan3_config,omitempty"`
}

// ISPConfig 运营商分流配置
type ISPConfig struct {
	Enabled    bool              `toml:"enabled" json:"enabled"`         // 是否启用运营商分流（按目的 IP 所属运营商选路）
	AutoDetect bool              `toml:"auto_detect" json:"auto_detect"` // 启动时检测各 WAN 的运营商并自动映射（默认 true）
	WANMapping map[string]string `toml:"wan_mapping" json:"wan_mapping"` // 手动指定 WAN 名 -> 运营商(telecom/unicom/mobile)，覆盖/补充自动检测
	Telecom    []string          `toml:"telecom" json:"telecom"`         // 电信 IP 段（可空，由加载器从公开源自动填充）
	Unicom     []string          `toml:"unicom" json:"unicom"`           // 联通 IP 段
	Mobile     []string          `toml:"mobile" json:"mobile"`           // 移动 IP 段
	Unmatched  string            `toml:"unmatched" json:"unmatched"`     // 未匹配到任何运营商时的出口：""=随机/默认路由，否则指定 WAN 名（如 wan1/wan2）
}

// Rule 分流规则
type Rule struct {
	Name      string   `toml:"name" json:"name"`
	Enabled   bool     `toml:"enabled" json:"enabled"`
	WAN       string   `toml:"wan" json:"wan"`
	BackupWAN string   `toml:"backup_wan" json:"backup_wan"` // 备 WAN：主 WAN 离线时自动切换（故障联动），可空
	Type      string   `toml:"type" json:"type"`             // custom, isp, app, game
	IPs       []string `toml:"ips" json:"ips"`
	Apps      []string `toml:"apps" json:"apps"`       // 应用规则的应用列表
	Game      string   `toml:"game" json:"game"`       // 游戏规则：对应的 .rules 文件名（去 .rules 后缀），其 CIDR 从该文件读取
	Domains   []string `toml:"domains" json:"domains"` // 域名规则：dnsmasq ipset=/域名/集合 联动（需配置 dnsmasq_conf_dir）
}

// DefaultRoutingConfig 返回默认配置
func DefaultRoutingConfig() *RoutingConfig {
	return &RoutingConfig{
		Enabled:      false,
		DefaultWAN:   "wan1",
		BalanceMode:  "balanced",
		BalanceRatio: "1:1",
		ISP: ISPConfig{
			Enabled:    true,
			AutoDetect: true,
			WANMapping: map[string]string{},
			Telecom:    []string{},
			Unicom:     []string{},
			Mobile:     []string{},
		},
		Proxy: ProxyConfig{
			Enabled:      false,
			ConfigPath:   "/etc/ShellClash/config.yaml",
			WAN:          "wan1",
			SyncInterval: 300,
		},
		Rules:        []Rule{},
		StaticRoutes: []StaticRoute{},
		OpenVPN:      openvpn.DefaultConfig(),
	}
}

// LoadRoutingConfig 加载策略路由配置
func LoadRoutingConfig(path string) (*RoutingConfig, error) {
	cfg := DefaultRoutingConfig()

	if path == "" {
		return cfg, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("读取路由配置文件失败: %w", err)
	}

	if _, err := toml.Decode(string(data), cfg); err != nil {
		return nil, fmt.Errorf("解析路由配置文件失败: %w", err)
	}
	// 补齐 [openvpn] 缺省值（旧配置无该段 / 仅写了部分字段）
	cfg.OpenVPN.Normalize()

	return cfg, nil
}

// SaveRoutingConfig 将配置写入 TOML 文件。
// 保存前重新读取最新文件并合并外部改动（如 vi 编辑新增的规则），
// 避免"内存配置整份覆盖"冲掉热重载窗口内的人工修改（同名规则以内存为准，文件独有规则保留）。
func SaveRoutingConfig(path string, cfg *RoutingConfig) error {
	// 只保存用户可控的字段（排除运行时注入的 MWAN3Config、ISP IP 段等）
	saveCfg := *cfg
	// 清除大数组避免写入巨量 IP 段（这些由远程/本地加载器管理）
	saveCfg.ISP.Telecom = nil
	saveCfg.ISP.Unicom = nil
	saveCfg.ISP.Mobile = nil
	saveCfg.MWAN3Config = nil

	// 合并文件里的外部规则改动（vi/sed 编辑，热重载窗口内可能未被内存吸收）
	if latest, err := LoadRoutingConfig(path); err == nil {
		saveCfg.Rules = mergeRules(latest.Rules, cfg.Rules)
	}

	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("创建路由配置文件失败: %w", err)
	}
	defer f.Close()

	encoder := toml.NewEncoder(f)
	if err := encoder.Encode(saveCfg); err != nil {
		return fmt.Errorf("写入路由配置文件失败: %w", err)
	}
	return nil
}

// mergeRules 合并两套规则：override（内存/API 权威）优先，同名规则覆盖；
// base（文件最新）中 override 没有的规则保留（保留外部手动新增），保持先后顺序。
func mergeRules(base, override []Rule) []Rule {
	seen := make(map[string]bool, len(override))
	merged := make([]Rule, 0, len(override)+len(base))
	for _, r := range override {
		if r.Name == "" {
			continue
		}
		merged = append(merged, r)
		seen[r.Name] = true
	}
	for _, r := range base {
		if r.Name != "" && !seen[r.Name] {
			merged = append(merged, r)
			seen[r.Name] = true
		}
	}
	return merged
}

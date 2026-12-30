package config

import (
	"fmt"
	"os"

	"github.com/BurntSushi/toml"
	"github.com/Wooo0/wan-manager/internal/dpi"
)

// Config 主配置结构
type Config struct {
	Server    ServerConfig    `toml:"server"`
	Collector CollectorConfig `toml:"collector"`
	WAN       []WANConfig     `toml:"wan"`
	DPI       dpi.DPIConfig   `toml:"dpi"`
}

// ServerConfig 服务配置
type ServerConfig struct {
	ListenAddr  string `toml:"listen_addr"`
	EnableLogin bool   `toml:"enable_login"` // 是否启用账号密码登录（默认 true）；false 时禁用登录框与首次初始化向导
	Token       string `toml:"token"`        // 静态 API 访问 token（备用/管理员通道）；为空则跳过静态 token 校验
	Username    string `toml:"username"`     // 账号密码登录：用户名（与 password 同时配置才启用登录）
	Password    string `toml:"password"`     // 账号密码登录：密码（明文，登录成功后签发会话 token）
	SessionTTL  int    `toml:"session_ttl"`  // 会话有效期（秒），默认 86400（24 小时）

	// APIKeys 专用 API 密钥（如 HA 采集器），可逐把绑定来源 IP 并默认只读。
	// TOML 写法：[[server.api_keys]] name/token/allow_ip/read_write
	APIKeys []APIKeyConfig `toml:"api_keys"`
}

// APIKeyConfig 一把专用 API 密钥。
// 与 [server] token（全权备用通道）不同：可绑定来源 IP 白名单，且默认只读（GET/HEAD）。
type APIKeyConfig struct {
	Name      string `toml:"name"`       // 用途备注，仅用于展示/日志
	Token     string `toml:"token"`      // 密钥明文；为空则该条忽略
	AllowIP   string `toml:"allow_ip"`   // 允许的来源 IP/CIDR，多个用逗号分隔；留空=不限来源
	ReadWrite bool   `toml:"read_write"` // false/缺省=只读（仅 GET/HEAD）；true=允许写操作
}

// CollectorConfig 采集配置
type CollectorConfig struct {
	Interval int          `toml:"interval"`
	MiWiFi   MiWiFiConfig `toml:"miwifi"`
}

// MiWiFiConfig 小米路由器 API 配置
type MiWiFiConfig struct {
	Password string `toml:"password"` // 路由器 admin 密码
}

// WANConfig WAN 口配置
type WANConfig struct {
	Name      string `toml:"name"`
	Interface string `toml:"interface"`
	Label     string `toml:"label"`
}

// DefaultConfig 返回默认配置
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			ListenAddr:  "auto", // auto = 自动检测 LAN IP 绑定（失败回退全接口）；也可写死如 "192.168.1.1:8899"
			EnableLogin: true,   // 默认启用账号密码登录（未设置账号时引导首次初始化）
			SessionTTL:  86400,  // 默认会话有效期 24 小时
		},
		Collector: CollectorConfig{
			Interval: 1,
		},
		WAN: []WANConfig{
			{Name: "wan1", Interface: "pppoe-wan", Label: "WAN1"},
			{Name: "wan2", Interface: "pppoe-wan_2", Label: "WAN2"},
		},
		DPI: dpi.DefaultDPIConfig(),
	}
}

// Load 从文件加载配置
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()

	if path == "" {
		return cfg, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("读取配置文件失败: %w", err)
	}

	if _, err := toml.Decode(string(data), cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}

	return cfg, nil
}

// SaveConfig 将配置写回 TOML 文件（供首次初始化等场景持久化服务端配置）。
func SaveConfig(path string, cfg *Config) error {
	if path == "" {
		return fmt.Errorf("配置文件路径为空")
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("创建配置文件失败: %w", err)
	}
	defer f.Close()
	if err := toml.NewEncoder(f).Encode(cfg); err != nil {
		return fmt.Errorf("写入配置文件失败: %w", err)
	}
	return nil
}

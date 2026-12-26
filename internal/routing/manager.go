package routing

import (
	"context"
	"fmt"
	"hash/fnv"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Wooo0/wan-manager/internal/dpi"
	"github.com/Wooo0/wan-manager/internal/openvpn"
	"github.com/Wooo0/wan-manager/internal/rules"
	ispdata "github.com/Wooo0/wan-manager/internal/rules/ispdata"
)

// cmdTimeout 外部命令（ipset/iptables/ip 等）的执行超时，防止工具卡死挂住管理器。
const cmdTimeout = 10 * time.Second

// runCmd 执行外部命令并带超时保护，返回命令错误由调用方处理。
// 如果命令在系统中不可用（开发/Mock 环境），直接返回 nil 并把命令记入 cmds（供测试断言）。
func (m *Manager) runCmd(name string, args ...string) error {
	if m.noSysTools {
		m.cmdsMu.Lock()
		m.cmds = append(m.cmds, strings.Join(append([]string{name}, args...), " "))
		m.cmdsMu.Unlock()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v 失败: %w (输出: %s)", name, args, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// 运营商内部键（与 ispdata / 配置 wan_mapping 保持一致）
const (
	opTelecom = "telecom"
	opUnicom  = "unicom"
	opMobile  = "mobile"
)

// Manager 策略路由管理器
type Manager struct {
	mu                  sync.RWMutex
	config              *RoutingConfig
	wanTable            map[string]int    // WAN 名称 -> 路由表编号
	wanInterface        map[string]string // WAN 名称 -> 实际网络设备名（如 pppoe-wan），用于查网关/探活
	active              bool
	noSysTools          bool // 开发环境无 ipset/iptables 时跳过系统操作
	detector            dpi.Detector
	appSets             map[string]string // app名称 -> ipset名称（动态维护）
	ispWAN              map[string]string // 运营商(telecom/unicom/mobile) -> WAN 名称
	ispDataSource       map[string]ispdata.Source
	ispLoaded           map[string][]string // 启动时加载的运营商 IP 段（Reload 时自动重新合并，防止保存/热重载清空）
	gameRulesDir        string
	ispMappingRefresher func() map[string]string // 启动/重载时刷新 ISP 映射的回调
	appliedStaticRoutes []StaticRoute            // 已下发成功的自定义静态路由（供清理与状态展示）

	vpn                  *openvpn.Manager                                         // OpenVPN 客户端插件进程管理
	vpnRulesActive       bool                                                     // VPN 分流规则（ipset/iptables/ip rule）是否已下发
	vpnAppliedDev        string                                                   // 已配置路由/NAT 的 VPN tun 设备名
	vpnTable             int                                                      // 当前 VPN 路由表编号
	vpnLan               string                                                   // 当前 VPN 规则绑定的 LAN 接口
	vpnPinIP             string                                                   // 已固定的 OpenVPN 服务端 /32 路由地址
	vpnV6Blocked         bool                                                     // 是否已下发 IPv6 防泄漏丢弃规则
	vpnWatchStop         chan struct{}                                            // VPN 连接状态巡检协程停止信号
	vpnDomainLastResolve time.Time                                                // 上次主动解析 VPN 域名的时间
	vpnLookupHost        func(ctx context.Context, host string) ([]string, error) // 域名解析函数（默认系统解析，测试可注入）

	proxyStop     chan struct{}    // 停止代理节点定时同步的信号
	proxyStopMu   sync.Mutex       // 保护 proxyStop 的启停
	proxyResult   *ProxySyncResult // 最近一次代理节点同步结果（供 API 展示）
	proxyResultMu sync.Mutex       // 保护 proxyResult

	cmds   []string // 开发/Mock 模式记录的命令（无系统工具时 runCmd 记录，供测试断言）
	cmdsMu sync.Mutex

	wanHealth    map[string]bool // WAN 名 -> 在线状态（故障联动探测结果）
	healthMu     sync.Mutex      // 保护 wanHealth
	healthStop   chan struct{}   // 停止健康探测的信号
	healthStopMu sync.Mutex      // 保护 healthStop 启停

	v6WANs map[string]bool // WAN 名 -> 是否有 IPv6 默认路由（双栈分流防护：无 v6 的 WAN 不参与 v6 分流）
}

// SetISPData 注入启动时加载的运营商 IP 段（远程优先、本地快照回退的结果）。
// Manager 持有后，Reload 时会自动把这些段合并回配置，避免保存/热重载后段数据丢失（显示为 0）。
func (m *Manager) SetISPData(loaded map[string][]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ispLoaded = loaded
}

// mergeISPLoaded 将注入的 ISP 段合并进配置（保留用户在配置里内联的自定义段，去重）。
// 必须在持有 m.mu 写锁时调用（Reload 内已持锁）。
func (m *Manager) mergeISPLoaded(cfg *RoutingConfig) {
	if len(m.ispLoaded) == 0 {
		return
	}
	mergeIPSSegments(&cfg.ISP.Telecom, m.ispLoaded[opTelecom])
	mergeIPSSegments(&cfg.ISP.Unicom, m.ispLoaded[opUnicom])
	mergeIPSSegments(&cfg.ISP.Mobile, m.ispLoaded[opMobile])
}

// mergeIPSSegments 把 src 合并进 dst（去重，保留已有）。
func mergeIPSSegments(dst *[]string, src []string) {
	if len(src) == 0 {
		return
	}
	seen := make(map[string]struct{}, len(*dst))
	for _, s := range *dst {
		seen[s] = struct{}{}
	}
	for _, s := range src {
		if _, ok := seen[s]; !ok {
			*dst = append(*dst, s)
			seen[s] = struct{}{}
		}
	}
}

// WANList 返回真正参与策略路由分流的 WAN 名列表（wanTable 的键，
// 即 config.toml 中 [[wan]] 定义的接口；不含 wan6/wan6_2 等 IPv6 逻辑接口）。
// 供前端「运营商未匹配出口 / 代理节点选路」下拉使用。
func (m *Manager) WANList() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	wans := make([]string, 0, len(m.wanTable))
	for wan := range m.wanTable {
		wans = append(wans, wan)
	}
	sort.Strings(wans)
	return wans
}

// NewManager 创建策略路由管理器
func NewManager(config *RoutingConfig, wanInterfaces []string) *Manager {
	if config != nil {
		config.OpenVPN.Normalize()
	}
	m := &Manager{
		config:       config,
		wanTable:     make(map[string]int),
		wanInterface: make(map[string]string),
		appSets:      make(map[string]string),
		ispWAN:       make(map[string]string),
		wanHealth:    make(map[string]bool),
		v6WANs:       make(map[string]bool),
		vpn:          openvpn.NewManager(),
	}

	// 检查 ipset 是否可用（Windows/开发环境跳过系统操作）
	if _, err := exec.LookPath("ipset"); err != nil {
		m.noSysTools = true
		log.Printf("路由管理器: ipset 不可用，跳过 ipset/iptables/ip 操作（Mock 模式）")
	}

	for i, wan := range wanInterfaces {
		m.wanTable[wan] = 100 + i
		m.wanInterface[wan] = wan
	}

	return m
}

// SetWANInterfaces 注入 WAN 名 -> 实际设备名映射（如 wan -> pppoe-wan）。
// 配置里 name 用于逻辑标识（路由表/规则），interface 是系统真实设备名，
// 查网关（ip route show dev <iface>）与健康探测必须用设备名，否则查不到网关、
// 路由表填不进去，fwmark 选路命中后走空表丢包。
func (m *Manager) SetWANInterfaces(ifaces map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for wan, iface := range ifaces {
		m.wanInterface[wan] = iface
	}
}

// SetDPIDetector 设置 DPI 检测器
func (m *Manager) SetDPIDetector(detector dpi.Detector) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.detector = detector
}

// SetISPOperatorMap 设置运营商 -> WAN 映射（由 main 启动时检测/配置得到，避免写死）。
func (m *Manager) SetISPOperatorMap(mapping map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ispWAN = mapping
}

// SetISPMappingRefresher 设置 ISP 映射刷新回调。
// 当 setupIPTables 发现某个运营商缺少 WAN 映射时，会调用此回调重新检测。
// 回调由 main 层注入（闭包捕获 WAN 配置和 isp.Detector），避免 routing 包产生循环依赖。
func (m *Manager) SetISPMappingRefresher(fn func() map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ispMappingRefresher = fn
}

// SetISPDataSource 设置各运营商 IP 段的来源（remote/local/empty），
// 由 main 启动时从 ispdata.LoadResult.Sources 注入，供 API / Web 展示。
func (m *Manager) SetISPDataSource(sources map[string]ispdata.Source) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ispDataSource = sources
}

// GetISPDataSource 返回某运营商的 IP 段来源（remote/local/empty）；未知返回空串。
func (m *Manager) GetISPDataSource(op string) ispdata.Source {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ispDataSource[op]
}

// SetGameRulesDir 设置游戏 .rules 目录（由 main 解析为绝对路径后传入）。
func (m *Manager) SetGameRulesDir(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gameRulesDir = dir
}

// GameRulesDir 返回当前游戏 .rules 目录（供 API 列举用）。
func (m *Manager) GameRulesDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.gameRulesDir
}

// readGameCIDRs 读取某个游戏的 .rules 文件并解析出已校验的 CIDR 列表。
func (m *Manager) readGameCIDRs(name string) ([]string, error) {
	if m.gameRulesDir == "" {
		return nil, fmt.Errorf("游戏规则目录未配置")
	}
	path := filepath.Join(m.gameRulesDir, name+".rules")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	rf, err := rules.ParseRuleFile(name+".rules", data)
	if err != nil {
		return nil, err
	}
	return rf.CIDRs, nil
}

// GetDPIDetector 获取 DPI 检测器
func (m *Manager) GetDPIDetector() dpi.Detector {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.detector
}

// Start 启动策略路由
func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 自定义静态路由独立于策略路由总开关，始终应用
	m.applyStaticRoutesLocked()
	// OpenVPN 客户端插件同样独立于策略路由总开关
	m.applyVPNLocked()
	m.ensureVPNWatchLocked()

	if !m.config.Enabled {
		if m.config.OpenVPN.Enabled && m.config.DNSMasqDir != "" {
			if err := m.writeDNSMasqConf(); err != nil {
				log.Printf("生成 dnsmasq 域名分流配置失败: %v", err)
			}
		}
		log.Println("策略路由未启用")
		return nil
	}

	log.Println("启动策略路由...")

	// 1. 创建 ipset 集合
	if err := m.createIPSets(); err != nil {
		return fmt.Errorf("创建 ipset 失败: %w", err)
	}

	// 2. 配置 iptables 规则
	if err := m.setupIPTables(); err != nil {
		return fmt.Errorf("配置 iptables 失败: %w", err)
	}

	// 3. 配置 ip rule
	if err := m.setupIPRules(); err != nil {
		return fmt.Errorf("配置 ip rule 失败: %w", err)
	}

	// 3.5 IPv6 双栈通道（镜像 ip6tables + ip -6 rule）
	if m.config.EnableV6 {
		// 先探测哪些 WAN 具备 v6 出口：无 v6 的 WAN 不参与 v6 分流，
		// 避免 fwmark 把 v6 流量引到空路由表丢包（防护）。
		m.detectV6CapableWANs()
		if err := m.createIPSetsV6(); err != nil {
			return fmt.Errorf("创建 v6 ipset 失败: %w", err)
		}
		if err := m.setupIPTablesV6(); err != nil {
			return fmt.Errorf("配置 ip6tables 失败: %w", err)
		}
		if err := m.setupIPRulesV6(); err != nil {
			return fmt.Errorf("配置 ip -6 rule 失败: %w", err)
		}
		log.Println("IPv6 双栈分流已启用（仅 v6 出口 WAN 参与）")
	}

	// 4. 注册 DPI 回调（检测器自身生命周期由 main 管理，
	// 这样即使策略路由关闭，DPI 流仍可在前端展示）
	if m.detector != nil {
		m.detector.RegisterCallback(m.onFlowDetected)
	}

	// 5. 代理节点固定选路：立即同步一次并按配置间隔定时刷新
	if m.config.Proxy.Enabled {
		m.startProxySync()
	}

	// 6. WAN 健康探测与故障联动（主备自动切换）
	m.startHealthMonitor()

	// 7. 生成 dnsmasq 域名分流配置（ipset=/域名/集合），让 DNS 解析自动灌入规则 ipset
	if err := m.writeDNSMasqConf(); err != nil {
		log.Printf("生成 dnsmasq 域名分流配置失败: %v", err)
	}

	m.active = true
	log.Println("策略路由启动成功")
	return nil
}

// Stop 停止策略路由
func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 自定义静态路由独立于策略路由是否激活，始终清理
	m.cleanupStaticRoutesLocked()
	// 停止 OpenVPN 巡检、清理其分流规则并终止进程
	m.stopVPNWatchLocked()
	m.cleanupVPNLocked()
	if m.vpn != nil {
		m.vpn.Stop()
	}

	if !m.active {
		return nil
	}

	log.Println("停止策略路由...")

	// 0. 停止代理节点定时同步与 WAN 健康探测
	m.stopProxySync()
	m.stopHealthMonitor()

	// 0.5 清理 IPv6 通道（先于 v4 的 ip rule 清理，互不干扰）
	if m.config.EnableV6 {
		m.cleanupV6()
	}

	// 1. 删除 ip rule
	m.cleanupIPRules()

	// 2. 删除 iptables 规则
	m.cleanupIPTables()

	// 3. 删除 ipset
	m.cleanupIPSets()

	m.active = false
	log.Println("策略路由已停止")
	return nil
}

// Reload 重新加载配置
func (m *Manager) Reload(config *RoutingConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 先清理上一轮自定义静态路由（策略路由关闭时也会清理/重建）
	m.cleanupStaticRoutesLocked()
	// 清理上一轮 VPN 分流规则（OpenVPN 进程由 Apply 按配置指纹决定是否重启）
	m.cleanupVPNLocked()

	// 先停止
	if m.active {
		m.stopProxySync()
		m.stopHealthMonitor()
		if m.config.EnableV6 {
			m.cleanupV6()
		}
		m.cleanupIPRules()
		m.cleanupIPTables()
		m.cleanupIPSets()
		m.active = false
	}

	// 更新配置：先把启动时加载的 ISP 段合并回来
	// （SaveRoutingConfig 写文件时会清空段数据，热重载/API 保存路径读回的文件配置段为空，
	//  必须在此补回，否则运营商分流 ipset 为空、前端段数显示 0）
	m.mergeISPLoaded(config)
	m.config = config

	// 重新启动
	if config.Enabled {
		if err := m.createIPSets(); err != nil {
			return err
		}
		if err := m.setupIPTables(); err != nil {
			return err
		}
		if err := m.setupIPRules(); err != nil {
			return err
		}
		if config.EnableV6 {
			m.detectV6CapableWANs()
			if err := m.createIPSetsV6(); err != nil {
				return err
			}
			if err := m.setupIPTablesV6(); err != nil {
				return err
			}
			if err := m.setupIPRulesV6(); err != nil {
				return err
			}
		}
		if config.Proxy.Enabled {
			m.startProxySync()
		}
		m.startHealthMonitor()
		m.active = true
		log.Println("策略路由重新加载成功")
	}

	// dnsmasq 域名分流：策略路由或 OpenVPN 任一启用时都需要生成（含 VPN 域名 -> vpn_dst）
	if config.DNSMasqDir != "" && (config.Enabled || config.OpenVPN.Enabled) {
		if err := m.writeDNSMasqConf(); err != nil {
			log.Printf("生成 dnsmasq 域名分流配置失败: %v", err)
		}
	}

	// 应用最新的自定义静态路由（与策略路由开关无关）
	m.applyStaticRoutesLocked()
	// 应用最新的 OpenVPN 配置与分流规则
	m.applyVPNLocked()
	m.ensureVPNWatchLocked()
	return nil
}

// IsActive 返回是否激活
func (m *Manager) IsActive() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.active
}

// GetConfig 获取当前配置
func (m *Manager) GetConfig() *RoutingConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.config
}

// GetConfigCopy 返回当前配置的深拷贝。
// 调用方（如 API 写入口）可安全地在副本上增删改规则后再传给 Reload，
// 不会与管理器内部持有的共享 config 指针产生 data race。
func (m *Manager) GetConfigCopy() *RoutingConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.config == nil {
		return nil
	}
	cp := *m.config
	if m.config.Rules != nil {
		cp.Rules = make([]Rule, len(m.config.Rules))
		copy(cp.Rules, m.config.Rules)
		// Rule 内部的切片也复制，避免共享底层数组
		for i := range cp.Rules {
			if m.config.Rules[i].IPs != nil {
				cp.Rules[i].IPs = append([]string(nil), m.config.Rules[i].IPs...)
			}
			if m.config.Rules[i].Apps != nil {
				cp.Rules[i].Apps = append([]string(nil), m.config.Rules[i].Apps...)
			}
		}
	}
	if m.config.StaticRoutes != nil {
		cp.StaticRoutes = append([]StaticRoute(nil), m.config.StaticRoutes...)
	}
	if m.config.OpenVPN.Rules != nil {
		cp.OpenVPN.Rules = make([]openvpn.Rule, len(m.config.OpenVPN.Rules))
		copy(cp.OpenVPN.Rules, m.config.OpenVPN.Rules)
		for i := range cp.OpenVPN.Rules {
			src := m.config.OpenVPN.Rules[i]
			cp.OpenVPN.Rules[i].Devices = append([]string(nil), src.Devices...)
			cp.OpenVPN.Rules[i].SrcIPs = append([]string(nil), src.SrcIPs...)
			cp.OpenVPN.Rules[i].DstIPs = append([]string(nil), src.DstIPs...)
			cp.OpenVPN.Rules[i].Domains = append([]string(nil), src.Domains...)
		}
	}
	return &cp
}

// gameIPSetName 返回某游戏规则对应的 ipset 名（与 createIPSets/setupIPTables 保持一致）。
func (m *Manager) gameIPSetName(rule Rule) string {
	key := rule.Game
	if key == "" {
		key = rule.Name
	}
	return "game_" + sanitizeName(key)
}

// setProxyResult 缓存最近一次代理节点同步结果（加锁）。
func (m *Manager) setProxyResult(r *ProxySyncResult) {
	m.proxyResultMu.Lock()
	defer m.proxyResultMu.Unlock()
	m.proxyResult = r
}

// GetProxyResult 返回最近一次代理节点同步结果；从未同步过返回 nil。
func (m *Manager) GetProxyResult() *ProxySyncResult {
	m.proxyResultMu.Lock()
	defer m.proxyResultMu.Unlock()
	if m.proxyResult == nil {
		return nil
	}
	cp := *m.proxyResult
	return &cp
}

// SyncProxyNodesNow 手动触发一次代理节点同步（幂等，不依赖路由是否启用，
// 集合不存在或系统工具不可用时自动跳过灌入，仅缓存解析结果）。
func (m *Manager) SyncProxyNodesNow() *ProxySyncResult {
	m.mu.RLock()
	pc := m.config.Proxy
	tableNum := m.wanTable[pc.WAN]
	m.mu.RUnlock()
	return m.syncProxyNodesLocked(pc, tableNum)
}

// syncProxyNodesLocked 解析 ShellClash 配置 -> 解析节点 IP -> 灌入 proxy_nodes ipset。
// 调用方须保证已持有 m.mu（读或写锁均可），pc/tableNum 为锁内取得的快照，
// 避免在持锁路径（如 Start/Reload 已持写锁）内再次获取 RLock 造成 RWMutex 死锁。
// 结果始终缓存，供 API / 前端展示。
func (m *Manager) syncProxyNodesLocked(pc ProxyConfig, tableNum int) *ProxySyncResult {
	result := &ProxySyncResult{ConfigPath: pc.ConfigPath, SyncedAt: time.Now()}
	defer m.setProxyResult(result)

	if pc.ConfigPath == "" {
		result.Error = "未配置 ShellClash 配置文件路径（proxy.config_path）"
		return result
	}
	servers, err := LoadShellClashServers(pc.ConfigPath)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	result.ServerCount = len(servers)
	if result.ServerCount == 0 {
		result.Error = "配置中未找到任何节点（proxies 为空）"
		return result
	}

	v4ips, v6ips, nodes := resolveNodeIPs(servers, net.DefaultResolver.LookupHost)
	result.Nodes = nodes
	result.IPCount = len(v4ips)
	result.V6IPCount = len(v6ips)

	if tableNum == 0 {
		result.Error = fmt.Sprintf("目标 WAN %q 未配置，规则不会生效（仅展示解析结果）", pc.WAN)
		return result
	}
	if len(v4ips) == 0 && len(v6ips) == 0 {
		result.Error = "未能解析出任何节点地址"
		return result
	}

	// 灌入 ipset（集合不存在或系统工具不可用时 runCmd 内部处理/跳过）
	if len(v4ips) > 0 {
		m.runCmd("ipset", "flush", proxySetName)
		for _, ip := range v4ips {
			m.runCmd("ipset", "add", proxySetName, ip, "-exist")
		}
	}
	// IPv6 节点集合（仅双栈启用时存在；不存在时 runCmd 失败被跳过）
	if len(v6ips) > 0 {
		m.runCmd("ipset", "flush", v6set(proxySetName))
		for _, ip := range v6ips {
			m.runCmd("ipset", "add", v6set(proxySetName), cidrV6(ip), "-exist")
		}
	}
	log.Printf("代理节点同步: %d 个节点 server -> IPv4 %d 个 / IPv6 %d 个（走 %s, mark %d）", result.ServerCount, result.IPCount, result.V6IPCount, pc.WAN, tableNum)
	return result
}

// startProxySync 启动代理节点同步：立即同步一次，并按配置间隔起定时器。
// 注意：调用方（Start/Reload）已持有 m.mu 写锁，此处不得再获取锁。
func (m *Manager) startProxySync() {
	m.stopProxySync()
	pc := m.config.Proxy
	tableNum := m.wanTable[pc.WAN]
	m.syncProxyNodesLocked(pc, tableNum)
	interval := pc.SyncInterval
	if interval <= 0 {
		return
	}
	m.proxyStopMu.Lock()
	m.proxyStop = make(chan struct{})
	stop := m.proxyStop
	m.proxyStopMu.Unlock()
	go func() {
		t := time.NewTicker(time.Duration(interval) * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				// 定时触发：在锁内取快照后再解析，避免持锁做 DNS/IO
				m.mu.RLock()
				pc := m.config.Proxy
				tableNum := m.wanTable[pc.WAN]
				m.mu.RUnlock()
				m.syncProxyNodesLocked(pc, tableNum)
			}
		}
	}()
	log.Printf("代理节点定时同步已启动（间隔 %d 秒）", interval)
}

// stopProxySync 停止代理节点定时同步。
func (m *Manager) stopProxySync() {
	m.proxyStopMu.Lock()
	defer m.proxyStopMu.Unlock()
	if m.proxyStop != nil {
		close(m.proxyStop)
		m.proxyStop = nil
	}
}

// dnsmasqDomainConfs 生成 dnsmasq 域名分流指令（ipset=/域名/集合）。
// 域名解析到的 IP 会被 dnsmasq 自动灌入规则 ipset，配合已有 iptables MARK 规则生效。
func (m *Manager) dnsmasqDomainConfs() []string {
	var lines []string
	for _, rule := range m.config.Rules {
		if !rule.Enabled || len(rule.Domains) == 0 {
			continue
		}
		if m.wanTable[rule.WAN] == 0 {
			continue
		}
		setName := fmt.Sprintf("rule_%s", sanitizeName(rule.Name))
		for _, d := range rule.Domains {
			d = strings.TrimSpace(d)
			if d == "" {
				continue
			}
			lines = append(lines, fmt.Sprintf("ipset=/%s/%s", d, setName))
		}
	}
	// OpenVPN 域名分流：解析结果自动灌入 vpn_dst，命中后走 VPN 路由表
	if m.config.OpenVPN.Enabled && m.config.OpenVPN.Mode != openvpn.ModeGlobal {
		for _, rule := range m.config.OpenVPN.Rules {
			if !rule.Enabled {
				continue
			}
			for _, d := range rule.Domains {
				d = strings.TrimSpace(d)
				if d == "" {
					continue
				}
				lines = append(lines, fmt.Sprintf("ipset=/%s/%s", d, vpnDstSet))
			}
		}
	}
	return lines
}

// writeDNSMasqConf 将域名分流规则写入 dnsmasq 配置目录并重启 dnsmasq 生效。
// dnsmasq_conf_dir 未配置时跳过（不做域名分流）。无域名规则时写空文件并同样重启，
// 保证旧配置被清掉（否则删除规则后分流仍残留）。
func (m *Manager) writeDNSMasqConf() error {
	dir := m.config.DNSMasqDir
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建 dnsmasq 配置目录失败: %w", err)
	}
	path := filepath.Join(dir, "wan-manager.conf")
	lines := m.dnsmasqDomainConfs()
	content := ""
	if len(lines) > 0 {
		content = "# Generated by wan-manager — 域名分流规则，请勿手动编辑\n" + strings.Join(lines, "\n") + "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("写入 dnsmasq 配置失败: %w", err)
	}
	if len(lines) > 0 {
		log.Printf("dnsmasq 域名分流: 写入 %d 条规则 -> %s", len(lines), path)
	}
	// 重启 dnsmasq 使配置生效（OpenWrt 惯例；命令不可用/开发环境由 runCmd 跳过）
	m.runCmd("/etc/init.d/dnsmasq", "restart")
	return nil
}

// createIPSets 创建 ipset 集合
func (m *Manager) createIPSets() error {
	// 为每个 WAN 口创建 ipset
	// 用 -exist：若集合已存在（上一轮残留/重启未清理）则复用而非报错。
	for wan := range m.wanTable {
		setName := fmt.Sprintf("wan_%s", wan)
		if err := m.runCmd("ipset", "create", setName, "hash:net", "-exist"); err != nil {
			return fmt.Errorf("创建 ipset %s 失败: %w", setName, err)
		}
		log.Printf("创建 ipset: %s", setName)
	}

	// 为代理节点创建 ipset（hash:ip，内容由 syncProxyNodes 动态灌入）
	if m.config.Proxy.Enabled {
		if err := m.runCmd("ipset", "create", proxySetName, "hash:ip", "-exist"); err != nil {
			return fmt.Errorf("创建 ipset %s 失败: %w", proxySetName, err)
		}
		m.runCmd("ipset", "flush", proxySetName)
		log.Printf("创建 ipset: %s (代理节点，动态填充)", proxySetName)
	}

	// 为运营商 IP 创建 ipset
	// 同样用 -exist 复用已存在集合，并用 flush 清空旧条目后重新灌入，
	// 避免上一轮“set already exists”导致整个切换失败。
	ispSets := map[string][]string{
		"isp_telecom": m.config.ISP.Telecom,
		"isp_unicom":  m.config.ISP.Unicom,
		"isp_mobile":  m.config.ISP.Mobile,
	}

	for name, ips := range ispSets {
		if err := m.runCmd("ipset", "create", name, "hash:net", "-exist"); err != nil {
			return fmt.Errorf("创建 ipset %s 失败: %w", name, err)
		}
		m.runCmd("ipset", "flush", name)
		// 添加 IP
		for _, ip := range ips {
			if err := m.runCmd("ipset", "add", name, ip, "-exist"); err != nil {
				log.Printf("添加 IP %s 到 %s 失败: %v", ip, name, err)
			}
		}
		log.Printf("创建 ipset: %s (%d 个 IP)", name, len(ips))
	}

	// 为自定义 / 应用 / 游戏规则创建 ipset（游戏规则复用 .rules 文件作为 IP 来源）
	for _, rule := range m.config.Rules {
		if !rule.Enabled {
			continue
		}
		switch rule.Type {
		case "app":
			setName := fmt.Sprintf("rule_%s", sanitizeName(rule.Name))
			if err := m.runCmd("ipset", "create", setName, "hash:net", "-exist"); err != nil {
				return fmt.Errorf("创建 ipset %s 失败: %w", setName, err)
			}
			m.runCmd("ipset", "flush", setName)
			log.Printf("创建应用规则 ipset: %s (%d 个应用，动态填充)", setName, len(rule.Apps))
		case "game":
			key := rule.Game
			if key == "" {
				key = rule.Name
			}
			setName := "game_" + sanitizeName(key)
			if err := m.runCmd("ipset", "create", setName, "hash:net", "-exist"); err != nil {
				return fmt.Errorf("创建游戏 ipset %s 失败: %w", setName, err)
			}
			m.runCmd("ipset", "flush", setName)
			cidrs, err := m.readGameCIDRs(key)
			if err != nil {
				log.Printf("游戏 %s 读取规则失败: %v", key, err)
				continue
			}
			for _, c := range cidrs {
				if err := m.runCmd("ipset", "add", setName, c, "-exist"); err != nil {
					log.Printf("添加 CIDR %s 到 %s 失败: %v", c, setName, err)
				}
			}
			log.Printf("创建游戏 ipset: %s (%d 个 CIDR) -> %s", setName, len(cidrs), rule.WAN)
		case "custom", "":
			setName := fmt.Sprintf("rule_%s", sanitizeName(rule.Name))
			if err := m.runCmd("ipset", "create", setName, "hash:ip", "-exist"); err != nil {
				return fmt.Errorf("创建 ipset %s 失败: %w", setName, err)
			}
			m.runCmd("ipset", "flush", setName)
			for _, ip := range rule.IPs {
				if err := m.runCmd("ipset", "add", setName, ip, "-exist"); err != nil {
					log.Printf("添加 IP %s 到 %s 失败: %v", ip, setName, err)
				}
			}
			log.Printf("创建规则 ipset: %s (%d 个 IP)", setName, len(rule.IPs))
		default:
			// isp 等类型不在此建 ipset（见上方运营商段）
			continue
		}
	}

	return nil
}

// commentArg 生成 iptables comment 匹配参数（用于命中统计与规则标识）。
// comment 内容去掉引号避免破坏 shell 引用。
func commentArg(name string) string {
	name = strings.ReplaceAll(name, `"`, "")
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	return fmt.Sprintf(`-m comment --comment "%s"`, name)
}

// setupIPTables 配置 iptables 规则
func (m *Manager) setupIPTables() error {
	// 创建自定义链
	m.runCmd("iptables", "-t", "mangle", "-N", "WAN_MANAGER")
	m.runCmd("iptables", "-t", "mangle", "-F", "WAN_MANAGER")

	// 将自定义链插入到 PREROUTING（LAN 转发流量）
	m.runCmd("iptables", "-t", "mangle", "-I", "PREROUTING", "-j", "WAN_MANAGER")
	// 同时挂 OUTPUT：路由器本地进程（如 ShellClash 透明代理 TPROXY/TUN）发起的连接
	// 走 OUTPUT 链而非 PREROUTING——若不挂 OUTPUT，proxy_nodes 等规则对"到代理节点的
	// 连接"不生效（fwmark 选路对本地流量同样适用）。
	m.runCmd("iptables", "-t", "mangle", "-I", "OUTPUT", "-j", "WAN_MANAGER")

	// 代理节点固定选路：第一优先级，插在链首（覆盖运营商分流与其它规则）。
	// 匹配 proxy_nodes 集合的目的 IP 直接 MARK 到指定 WAN 的路由表。
	if m.config.Proxy.Enabled {
		targetWAN := m.effectiveWAN(m.config.Proxy.WAN, "")
		tableNum := m.wanTable[targetWAN]
		if tableNum == 0 {
			log.Printf("代理节点选路跳过: 未知的 WAN 口 %q", m.config.Proxy.WAN)
		} else {
			cmd := fmt.Sprintf("iptables -t mangle -I WAN_MANAGER -m set --match-set %s dst -j MARK --set-mark %d %s", proxySetName, tableNum, commentArg("proxy_nodes"))
			if err := m.runCmd("sh", "-c", cmd); err != nil {
				log.Printf("添加代理节点选路规则失败: %v", err)
			} else {
				log.Printf("代理节点选路: 节点流量 -> %s (mark %d)", targetWAN, tableNum)
			}
		}
	}

	// 为每个自定义/应用/游戏规则添加 MARK（主 WAN 离线时自动切备 WAN）
	for _, rule := range m.config.Rules {
		if !rule.Enabled {
			continue
		}
		setName := fmt.Sprintf("rule_%s", sanitizeName(rule.Name))
		if rule.Type == "game" {
			setName = m.gameIPSetName(rule)
		}
		targetWAN := m.effectiveWAN(rule.WAN, rule.BackupWAN)
		tableNum := m.wanTable[targetWAN]
		if tableNum == 0 {
			log.Printf("未知的 WAN 口: %s", rule.WAN)
			continue
		}
		// 匹配 ipset 后打 mark
		cmd := fmt.Sprintf("iptables -t mangle -A WAN_MANAGER -m set --match-set %s dst -j MARK --set-mark %d %s", setName, tableNum, commentArg(rule.Name))
		if err := m.runCmd("sh", "-c", cmd); err != nil {
			return fmt.Errorf("添加 iptables 规则失败: %w", err)
		}
		if targetWAN != rule.WAN {
			log.Printf("添加规则: %s -> %s（主 %s 离线，切备） (mark %d)", rule.Name, targetWAN, rule.WAN, tableNum)
		} else {
			log.Printf("添加规则: %s -> %s (mark %d)", rule.Name, targetWAN, tableNum)
		}
	}

	// 运营商分流规则（映射由启动时检测得到，避免写死 wan1/wan2）
	if m.config.ISP.Enabled {
		// 检查 ispWAN 是否缺失（启动时检测失败/网络未就绪），
		// 若已注入 refresher 则尝试重新检测（Reload/Web UI 切换 ISP 时生效）。
		needsRefresh := false
		for _, op := range []string{opTelecom, opUnicom, opMobile} {
			if _, ok := m.ispWAN[op]; !ok {
				needsRefresh = true
				break
			}
		}
		if needsRefresh && m.ispMappingRefresher != nil {
			log.Printf("运营商分流: ispWAN 映射不完整，尝试重新检测...")
			if opWAN := m.ispMappingRefresher(); len(opWAN) > 0 {
				for op, wan := range opWAN {
					m.ispWAN[op] = wan
				}
				log.Printf("运营商分流: 重新检测到 %d 个 WAN 映射", len(opWAN))
			}
		}

		ispSets := map[string]string{
			"isp_telecom": opTelecom,
			"isp_unicom":  opUnicom,
			"isp_mobile":  opMobile,
		}
		for setName, op := range ispSets {
			wan, ok := m.ispWAN[op]
			if !ok {
				log.Printf("运营商分流跳过 %s: 未检测到对应 WAN（如需可用请在 wan_mapping 手动指定）", op)
				continue
			}
			tableNum := m.wanTable[wan]
			if tableNum == 0 {
				continue
			}
			cmd := fmt.Sprintf("iptables -t mangle -A WAN_MANAGER -m set --match-set %s dst -j MARK --set-mark %d %s", setName, tableNum, commentArg("isp_"+op))
			if err := m.runCmd("sh", "-c", cmd); err != nil {
				log.Printf("添加运营商分流规则失败: %v", err)
			} else {
				log.Printf("运营商分流: %s -> %s (mark %d)", op, wan, tableNum)
			}
		}

		// 未匹配到任何运营商的流量：可指定统一出口，否则保持默认/随机路由
		if m.config.ISP.Unmatched != "" {
			wan := m.config.ISP.Unmatched
			tableNum := m.wanTable[wan]
			if tableNum != 0 {
				cmd := fmt.Sprintf("iptables -t mangle -A WAN_MANAGER "+
					"-m mark --mark 0x0 "+
					"-m set ! --match-set isp_telecom dst "+
					"-m set ! --match-set isp_unicom dst "+
					"-m set ! --match-set isp_mobile dst "+
					"-j MARK --set-mark %d %s", tableNum, commentArg("isp_unmatched"))
				if err := m.runCmd("sh", "-c", cmd); err != nil {
					log.Printf("添加运营商未匹配出口规则失败: %v", err)
				} else {
					log.Printf("运营商未匹配出口: -> %s (mark %d)", wan, tableNum)
				}
			}
		}
	}

	return nil
}

// setupIPRules 配置 ip rule
func (m *Manager) setupIPRules() error {
	for wan, tableNum := range m.wanTable {
		// 添加 ip rule：匹配 mark 走对应路由表
		cmd := fmt.Sprintf("ip rule add fwmark %d table %d", tableNum, tableNum)
		if err := m.runCmd("sh", "-c", cmd); err != nil {
			log.Printf("添加 ip rule 失败: %v", err)
		}

		// 复制默认路由到自定义表
		// 获取 WAN 口的网关
		gateway := m.getWANGateway(wan)
		if gateway != "" {
			// 明确绑定真实设备（pppoe-wan/pppoe-wan_2），避免多默认路由时 via 走错设备
			iface := m.wanInterface[wan]
			cmd := fmt.Sprintf("ip route add default via %s dev %s table %d", gateway, iface, tableNum)
			if err := m.runCmd("sh", "-c", cmd); err != nil {
				log.Printf("配置路由表失败: %v", err)
			}
			log.Printf("配置路由表 %d: 默认网关 %s dev %s", tableNum, gateway, iface)
		}
	}
	return nil
}

// getWANGateway 获取 WAN 口的默认网关。
// 必须用实际设备名（wanInterface 映射，如 pppoe-wan）查询——
// 配置的 name 只是逻辑标识，直接用 name 查 ip route 会因设备不存在而拿不到网关，
// 导致路由表填不进去、fwmark 选路命中后走空表丢包。
func (m *Manager) getWANGateway(wan string) string {
	iface := m.wanInterface[wan]
	if iface == "" {
		iface = wan
	}
	// 从 ip route 获取默认网关
	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", "route", "show", "dev", iface).Output()
	if err != nil {
		return ""
	}
	lines := strings.Split(string(out), "\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "default via") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				return fields[2]
			}
		}
	}
	return ""
}

// cleanupIPRules 清理 ip rule
func (m *Manager) cleanupIPRules() {
	for _, tableNum := range m.wanTable {
		cmd := fmt.Sprintf("ip rule del fwmark %d table %d 2>/dev/null", tableNum, tableNum)
		if err := m.runCmd("sh", "-c", cmd); err != nil {
			log.Printf("删除 ip rule 失败: %v", err)
		}
		cmd = fmt.Sprintf("ip route flush table %d 2>/dev/null", tableNum)
		if err := m.runCmd("sh", "-c", cmd); err != nil {
			log.Printf("清理路由表失败: %v", err)
		}
	}
}

// cleanupIPTables 清理 iptables 规则
func (m *Manager) cleanupIPTables() {
	m.runCmd("iptables", "-t", "mangle", "-D", "PREROUTING", "-j", "WAN_MANAGER")
	m.runCmd("iptables", "-t", "mangle", "-D", "OUTPUT", "-j", "WAN_MANAGER")
	m.runCmd("iptables", "-t", "mangle", "-F", "WAN_MANAGER")
	m.runCmd("iptables", "-t", "mangle", "-X", "WAN_MANAGER")
}

// cleanupIPSets 清理 ipset
func (m *Manager) cleanupIPSets() {
	for wan := range m.wanTable {
		setName := fmt.Sprintf("wan_%s", wan)
		m.runCmd("ipset", "destroy", setName)
	}
	m.runCmd("ipset", "destroy", proxySetName)
	for _, name := range []string{"isp_telecom", "isp_unicom", "isp_mobile"} {
		m.runCmd("ipset", "destroy", name)
	}
	for _, rule := range m.config.Rules {
		if rule.Type == "game" {
			m.runCmd("ipset", "destroy", m.gameIPSetName(rule))
			continue
		}
		setName := fmt.Sprintf("rule_%s", sanitizeName(rule.Name))
		m.runCmd("ipset", "destroy", setName)
	}
}

// sanitizeName 清理名称（用于 ipset 名称）。
// 名称全为非 ASCII（如纯中文）时退化为 hash，避免多条规则 ipset 名撞成空串互相冲突。
func sanitizeName(name string) string {
	name = strings.ToLower(name)
	name = strings.ReplaceAll(name, " ", "_")
	name = strings.ReplaceAll(name, "-", "_")
	// 只保留字母数字下划线
	var result []byte
	for _, c := range []byte(name) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			result = append(result, c)
		}
	}
	if len(result) > 20 {
		result = result[:20]
	}
	if len(result) == 0 {
		h := fnv.New32a()
		h.Write([]byte(name))
		return fmt.Sprintf("r%08x", h.Sum32())
	}
	return string(result)
}

// hasAppRules 检查是否有启用的应用规则
func (m *Manager) hasAppRules() bool {
	for _, rule := range m.config.Rules {
		if rule.Enabled && rule.Type == "app" && len(rule.Apps) > 0 {
			return true
		}
	}
	return false
}

// onFlowDetected DPI 流识别回调 - 根据应用规则动态添加 IP 到 ipset
func (m *Manager) onFlowDetected(flow *dpi.FlowInfo) {
	if !flow.Detected || flow.Application == "" {
		return
	}

	// 在锁内仅收集需要执行的规则，避免在持锁状态下执行阻塞式外部命令
	type ipsetTarget struct {
		setName string
		dstIP   string
		wan     string
	}
	var targets []ipsetTarget

	m.mu.RLock()
	for _, rule := range m.config.Rules {
		if !rule.Enabled || rule.Type != "app" {
			continue
		}

		matched := false
		for _, app := range rule.Apps {
			if app == flow.Application {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}

		setName := fmt.Sprintf("rule_%s", sanitizeName(rule.Name))
		tableNum := m.wanTable[rule.WAN]
		if tableNum == 0 {
			continue
		}
		targets = append(targets, ipsetTarget{
			setName: setName,
			dstIP:   flow.DstIP,
			wan:     rule.WAN,
		})
	}
	m.mu.RUnlock()

	// 锁外执行 ipset 命令，避免阻塞管理器的读路径
	for _, t := range targets {
		if err := m.runCmd("ipset", "add", t.setName, t.dstIP, "-exist"); err != nil {
			log.Printf("应用分流失败: %s -> %s (IP: %s): %v", flow.Application, t.wan, t.dstIP, err)
			continue
		}
		log.Printf("应用分流: %s -> %s (IP: %s)", flow.Application, t.wan, t.dstIP)
	}
}

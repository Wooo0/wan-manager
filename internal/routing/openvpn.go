package routing

import (
	"context"
	"fmt"
	"log"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wooo0/wan-manager/internal/openvpn"
)

// OpenVPN 分流通道路由相关常量。
const (
	// VPN 流量 fwmark：使用 mwan3 掩码（0x3f00）之外的位，避免与 mwan3 的 wan（0x100）/wan_2（0x300）
	// 以及 ShellClash 等标记冲突；否则回程包或普通 WAN2 流量会被 mwan3 打标后误命中 VPN 路由表。
	vpnFWMark     = 0x4000
	vpnFWMarkMask = "0x4000/0x4000"
	vpnTableWait  = 2 * time.Second
	// VPN 域名主动解析：不依赖 LAN DNS 查询经过 dnsmasq（路由器可能启用 AdGuardHome/ShellClash 等
	// DNS 前端，或 dnsmasq 命中缓存不下发 ipset），由程序直接解析并写入 vpn_dst，并定期刷新 IP 变化。
	vpnDomainResolveInterval = 60 * time.Second
	vpnDomainResolveTimeout  = 2 * time.Second
)

// VPN 专用 ipset 集合名。
const (
	vpnSrcMacSet = "vpn_src_mac" // 源设备 MAC（hash:mac）
	vpnSrcIPSet  = "vpn_src_ip"  // 源 IP/CIDR（hash:net）
	vpnDstSet    = "vpn_dst"     // 目标 IP/CIDR 或 dnsmasq 域名解析结果（hash:net）
)

const vpnChain = "WAN_MANAGER_VPN"

// applyVPNLocked 应用 OpenVPN 配置：重建 VPN 分流规则并按需启动进程。
// 调用方须持有 m.mu 写锁。OpenVPN 独立于策略路由总开关。
func (m *Manager) applyVPNLocked() {
	if m.config == nil {
		return
	}
	if m.vpn == nil {
		m.vpn = openvpn.NewManager()
	}
	m.cleanupVPNLocked()

	cfg := m.config.OpenVPN
	cfg.Normalize()
	if !cfg.Enabled {
		if err := m.vpn.Apply(cfg); err != nil {
			log.Printf("停止 OpenVPN 失败: %v", err)
		}
		return
	}
	if err := openvpn.EnsureDataDir(cfg.DataDirResolved()); err != nil {
		log.Printf("准备 OpenVPN 数据目录失败: %v", err)
	}

	// 开发/Mock 模式（系统无 ipset）：只记录规则命令，不实际拉起 OpenVPN 进程
	if m.noSysTools {
		m.setupVPNRulesLocked(cfg)
		m.reconcileVPNLockedWithState(false, "")
		return
	}

	// 插件按需从远端下载（OpenWrt 官方软件源 .ipk，或自定义 download_url）：
	// 安装完成后由 OpenVPNInstall 重新进入本流程启动进程并下发分流规则。
	if !openvpn.BinaryInstalled(cfg) {
		if m.vpn.IsInstalling() {
			log.Printf("OpenVPN 插件正在安装中，等待安装完成...")
		} else {
			log.Printf("OpenVPN 插件未安装，开始自动下载安装（%s）", cfg.DataDirResolved())
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cancel()
				if _, err := m.OpenVPNInstall(ctx); err != nil {
					log.Printf("自动下载 OpenVPN 插件失败: %v", err)
				}
			}()
		}
		return
	}

	// 先确保 OpenVPN 进程能够启动（.ovpn/账号密码齐备），
	// 失败时不安装分流规则，避免把命中流量打进 unreachable 表导致断网。
	if err := m.vpn.Apply(cfg); err != nil {
		log.Printf("OpenVPN 启用失败（未安装分流规则）: %v", err)
		return
	}
	m.setupVPNRulesLocked(cfg)
	m.reconcileVPNAndLocked()
}

// setupVPNRulesLocked 创建 VPN 的 ipset / iptables 链 / ip rule 与路由表保底路由。
func (m *Manager) setupVPNRulesLocked(cfg openvpn.Config) {
	lan := cfg.LanInterface
	table := strconv.Itoa(cfg.Table)
	m.vpnRulesActive = true
	m.vpnLan = lan
	m.vpnTable = cfg.Table
	m.vpnAppliedDev = ""
	m.vpnV6Blocked = false
	m.vpnDomainLastResolve = time.Time{}

	// 1. ipset 集合（重载时 flush 后重灌）
	m.runCmd("ipset", "create", vpnSrcMacSet, "hash:mac", "-exist")
	m.runCmd("ipset", "flush", vpnSrcMacSet)
	m.runCmd("ipset", "create", vpnSrcIPSet, "hash:net", "-exist")
	m.runCmd("ipset", "flush", vpnSrcIPSet)
	m.runCmd("ipset", "create", vpnDstSet, "hash:net", "-exist")
	m.runCmd("ipset", "flush", vpnDstSet)

	macs, srcs, dsts := collectVPNRuleEntries(cfg.Rules)
	for _, mac := range macs {
		m.runCmd("ipset", "add", vpnSrcMacSet, mac, "-exist")
	}
	for _, cidr := range srcs {
		m.runCmd("ipset", "add", vpnSrcIPSet, cidr, "-exist")
	}
	for _, cidr := range dsts {
		m.runCmd("ipset", "add", vpnDstSet, cidr, "-exist")
	}
	// 主动解析启用的域名规则并灌入 vpn_dst（域名解析结果可能随时变化，后续巡检会定期刷新）
	m.refreshVPNDomainIPsLocked(cfg)

	// 2. iptables mangle 自定义链（挂在 PREROUTING 链首，优先于 WAN_MANAGER）
	m.runCmd("iptables", "-t", "mangle", "-N", vpnChain)
	m.runCmd("iptables", "-t", "mangle", "-F", vpnChain)

	if cfg.Mode == openvpn.ModeGlobal {
		cmd := fmt.Sprintf("iptables -t mangle -A %s -i %s -j MARK --set-mark %d %s",
			vpnChain, lan, vpnFWMark, commentArg("openvpn_global"))
		if err := m.runCmd("sh", "-c", cmd); err != nil {
			log.Printf("添加 OpenVPN 全局分流规则失败: %v", err)
		}
	} else {
		if len(macs) > 0 {
			cmd := fmt.Sprintf("iptables -t mangle -A %s -i %s -m set --match-set %s src -j MARK --set-mark %d %s",
				vpnChain, lan, vpnSrcMacSet, vpnFWMark, commentArg("openvpn_src_mac"))
			if err := m.runCmd("sh", "-c", cmd); err != nil {
				log.Printf("添加 OpenVPN 设备分流规则失败: %v", err)
			}
		}
		if len(srcs) > 0 {
			cmd := fmt.Sprintf("iptables -t mangle -A %s -i %s -m set --match-set %s src -j MARK --set-mark %d %s",
				vpnChain, lan, vpnSrcIPSet, vpnFWMark, commentArg("openvpn_src_ip"))
			if err := m.runCmd("sh", "-c", cmd); err != nil {
				log.Printf("添加 OpenVPN 源 IP 分流规则失败: %v", err)
			}
		}
		if len(dsts) > 0 || hasEnabledVPNDomains(cfg.Rules) {
			// 仅有域名规则时 dsts 为空，但 dnsmasq 会把解析结果动态灌入 vpn_dst，
			// 必须始终下发匹配 vpn_dst 的 MARK 规则，否则纯域名规则不会生效。
			cmd := fmt.Sprintf("iptables -t mangle -A %s -i %s -m set --match-set %s dst -j MARK --set-mark %d %s",
				vpnChain, lan, vpnDstSet, vpnFWMark, commentArg("openvpn_dst"))
			if err := m.runCmd("sh", "-c", cmd); err != nil {
				log.Printf("添加 OpenVPN 目标 IP/域名分流规则失败: %v", err)
			}
		}
	}
	// 命中 VPN mark 的包直接 ACCEPT 出 mangle 表，避免后续 WAN_MANAGER/运营商规则覆盖 mark
	acceptCmd := fmt.Sprintf("iptables -t mangle -A %s -m mark --mark %s -j ACCEPT", vpnChain, vpnFWMarkMask)
	if err := m.runCmd("sh", "-c", acceptCmd); err != nil {
		log.Printf("添加 OpenVPN ACCEPT 规则失败: %v", err)
	}
	// 保证 VPN 链位于 PREROUTING 最前（先于 WAN_MANAGER 的 -I 插入）
	m.runCmd("iptables", "-t", "mangle", "-I", "PREROUTING", "1", "-j", vpnChain)

	// 3. 独立路由表 + fwmark 规则
	m.runCmd("sh", "-c", fmt.Sprintf("ip rule del fwmark %d table %d 2>/dev/null", vpnFWMark, cfg.Table))
	if err := m.runCmd("ip", "rule", "add", "fwmark", strconv.Itoa(vpnFWMark), "table", table); err != nil {
		log.Printf("添加 OpenVPN ip rule 失败: %v", err)
	}
	m.runCmd("sh", "-c", fmt.Sprintf("ip route flush table %d 2>/dev/null", cfg.Table))
	// 未连接时先放 unreachable，防止命中 mark 的流量回落到主表造成 VPN 泄漏
	m.runCmd("ip", "route", "replace", "unreachable", "default", "table", table)

	// 4. 固定 OpenVPN 服务端流量走指定物理 WAN（/32 主机路由写入主表）
	m.setupVPNServerPinLocked(cfg)
}

// setupVPNServerPinLocked 为 OpenVPN 服务端地址添加 /32 主机路由，避免多 WAN 下绕回/环路。
func (m *Manager) setupVPNServerPinLocked(cfg openvpn.Config) {
	if m.noSysTools {
		return
	}
	content, err := openvpn.ReadOvpn(cfg.DataDirResolved())
	if err != nil {
		return
	}
	info := openvpn.ParseInfo(content)
	serverIP := m.resolveVPNServerIPv4(info)
	if serverIP == "" {
		return
	}
	wan := m.chooseVPNBindWAN(cfg)
	if wan == "" {
		return
	}
	iface := m.wanInterface[wan]
	gw := m.getWANGateway(wan)
	if iface == "" || gw == "" {
		log.Printf("OpenVPN 服务端固定路由跳过: WAN %s 未取到网关/接口", wan)
		return
	}
	m.runCmd("ip", "route", "replace", serverIP+"/32", "via", gw, "dev", iface)
	m.vpnPinIP = serverIP
	log.Printf("OpenVPN 服务端 %s 固定走 %s（via %s dev %s）", serverIP, wan, gw, iface)
}

// chooseVPNBindWAN 选择承载 OpenVPN 连接的物理 WAN（配置优先，否则选第一个有网关的 WAN）。
func (m *Manager) chooseVPNBindWAN(cfg openvpn.Config) string {
	if cfg.BindWAN != "" && m.wanTable[cfg.BindWAN] != 0 {
		return cfg.BindWAN
	}
	wans := make([]string, 0, len(m.wanTable))
	for w := range m.wanTable {
		wans = append(wans, w)
	}
	sort.Strings(wans)
	if m.noSysTools {
		if len(wans) > 0 {
			return wans[0]
		}
		return ""
	}
	for _, w := range wans {
		if m.getWANGateway(w) != "" {
			return w
		}
	}
	if len(wans) > 0 {
		return wans[0]
	}
	return ""
}

// resolveVPNServerIPv4 从 .ovpn 的 remote 列表中解析一个 IPv4 服务端地址（域名会做 DNS 解析）。
func (m *Manager) resolveVPNServerIPv4(info openvpn.Info) string {
	for _, r := range info.Remotes {
		if ip := net.ParseIP(r.Host); ip != nil {
			if v4 := ip.To4(); v4 != nil {
				return v4.String()
			}
		}
	}
	if m.noSysTools {
		return ""
	}
	for _, r := range info.Remotes {
		if ip := net.ParseIP(r.Host); ip != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		ips, err := net.DefaultResolver.LookupHost(ctx, r.Host)
		cancel()
		if err != nil {
			continue
		}
		for _, s := range ips {
			if ip := net.ParseIP(s); ip != nil {
				if v4 := ip.To4(); v4 != nil {
					return v4.String()
				}
			}
		}
	}
	return ""
}

// hasEnabledVPNDomains 是否存在任一启用的域名规则（域名由 dnsmasq 动态灌入 vpn_dst）。
func hasEnabledVPNDomains(rules []openvpn.Rule) bool {
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		for _, d := range r.Domains {
			if strings.TrimSpace(d) != "" {
				return true
			}
		}
	}
	return false
}

// collectVPNDomains 汇总所有启用规则中的域名（去重、去空白）。
func collectVPNDomains(rules []openvpn.Rule) []string {
	seen := map[string]bool{}
	var domains []string
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		for _, d := range r.Domains {
			d = strings.TrimSpace(d)
			if d == "" || seen[d] {
				continue
			}
			seen[d] = true
			domains = append(domains, d)
		}
	}
	return domains
}

// resolveVPNDomainIPv4s 并发解析域名列表，返回去重排序后的 IPv4 地址。
func (m *Manager) resolveVPNDomainIPv4s(domains []string) []string {
	var mu sync.Mutex
	seen := map[string]bool{}
	var out []string
	var wg sync.WaitGroup
	for _, d := range domains {
		wg.Add(1)
		go func(domain string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), vpnDomainResolveTimeout)
			defer cancel()
			hosts, err := m.lookupHost(ctx, domain)
			if err != nil {
				log.Printf("OpenVPN 域名解析失败 %s: %v", domain, err)
				return
			}
			for _, h := range hosts {
				ip := net.ParseIP(strings.TrimSpace(h))
				if ip == nil {
					continue
				}
				v4 := ip.To4()
				if v4 == nil {
					continue
				}
				s := v4.String()
				mu.Lock()
				if !seen[s] {
					seen[s] = true
					out = append(out, s)
				}
				mu.Unlock()
			}
		}(d)
	}
	wg.Wait()
	sort.Strings(out)
	return out
}

// lookupHost 使用注入的解析器或系统解析器；Mock/测试模式未注入解析器时跳过真实 DNS。
func (m *Manager) lookupHost(ctx context.Context, host string) ([]string, error) {
	if m.vpnLookupHost != nil {
		return m.vpnLookupHost(ctx, host)
	}
	if m.noSysTools {
		return nil, nil
	}
	return net.DefaultResolver.LookupHost(ctx, host)
}

// refreshVPNDomainIPsLocked 主动解析启用的域名并写入 vpn_dst（按间隔节流）。
// 不依赖 dnsmasq ipset 注入：LAN DNS 被 AdGuardHome/ShellClash 接管、或 dnsmasq 命中缓存时
// 都不会触发 ipset，导致域名流量绕过 VPN。
func (m *Manager) refreshVPNDomainIPsLocked(cfg openvpn.Config) {
	if !m.vpnRulesActive || cfg.Mode == openvpn.ModeGlobal {
		return
	}
	if m.vpnLookupHost == nil && m.noSysTools {
		return
	}
	now := time.Now()
	if !m.vpnDomainLastResolve.IsZero() && now.Sub(m.vpnDomainLastResolve) < vpnDomainResolveInterval {
		return
	}
	domains := collectVPNDomains(cfg.Rules)
	if len(domains) == 0 {
		return
	}
	m.vpnDomainLastResolve = now
	ips := m.resolveVPNDomainIPv4s(domains)
	for _, ip := range ips {
		m.runCmd("ipset", "add", vpnDstSet, ip, "-exist")
	}
	if len(ips) > 0 {
		log.Printf("OpenVPN 域名分流: 主动解析 %d 个域名 -> %d 个 IP 写入 %s", len(domains), len(ips), vpnDstSet)
	}
}

// collectVPNRuleEntries 汇总所有启用规则中的 MAC / 源 CIDR / 目标 CIDR（去重）。
func collectVPNRuleEntries(rules []openvpn.Rule) (macs, srcs, dsts []string) {
	macSeen := map[string]bool{}
	srcSeen := map[string]bool{}
	dstSeen := map[string]bool{}
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		r.Normalize()
		for _, mac := range r.Devices {
			if !macSeen[mac] {
				macSeen[mac] = true
				macs = append(macs, mac)
			}
		}
		for _, c := range r.SrcIPs {
			if !srcSeen[c] {
				srcSeen[c] = true
				srcs = append(srcs, c)
			}
		}
		for _, c := range r.DstIPs {
			if !dstSeen[c] {
				dstSeen[c] = true
				dsts = append(dsts, c)
			}
		}
	}
	return macs, srcs, dsts
}

// cleanupVPNLocked 清理 VPN 分流规则与状态（幂等，可在未启用时重复调用）。
func (m *Manager) cleanupVPNLocked() {
	m.removeVPNDevRulesLocked()
	if m.vpnV6Blocked {
		m.runCmd("ip6tables", "-D", "FORWARD", "-i", m.vpnLan, "-j", "DROP")
		m.vpnV6Blocked = false
	}
	if !m.vpnRulesActive {
		return
	}
	m.runCmd("iptables", "-t", "mangle", "-D", "PREROUTING", "-j", vpnChain)
	m.runCmd("iptables", "-t", "mangle", "-F", vpnChain)
	m.runCmd("iptables", "-t", "mangle", "-X", vpnChain)
	if m.vpnTable != 0 {
		m.runCmd("sh", "-c", fmt.Sprintf("ip rule del fwmark %d table %d 2>/dev/null", vpnFWMark, m.vpnTable))
		m.runCmd("sh", "-c", fmt.Sprintf("ip route flush table %d 2>/dev/null", m.vpnTable))
	}
	for _, set := range []string{vpnSrcMacSet, vpnSrcIPSet, vpnDstSet} {
		m.runCmd("ipset", "destroy", set)
	}
	if m.vpnPinIP != "" {
		m.runCmd("ip", "route", "del", m.vpnPinIP+"/32")
		m.vpnPinIP = ""
	}
	m.vpnRulesActive = false
	m.vpnTable = 0
	m.vpnLan = ""
	m.vpnDomainLastResolve = time.Time{}
}

// removeVPNDevRulesLocked 删除绑定到当前 tun 设备的 NAT/转发与回程放行规则。
func (m *Manager) removeVPNDevRulesLocked() {
	dev := m.vpnAppliedDev
	if dev == "" {
		return
	}
	m.runCmd("iptables", "-t", "nat", "-D", "POSTROUTING", "-o", dev, "-j", "MASQUERADE")
	m.runCmd("iptables", "-D", "FORWARD", "-i", m.vpnLan, "-o", dev, "-j", "ACCEPT")
	m.runCmd("iptables", "-D", "FORWARD", "-i", dev, "-o", m.vpnLan, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT")
	m.runCmd("iptables", "-t", "mangle", "-D", vpnChain, "-i", dev, "-j", "ACCEPT")
	m.vpnAppliedDev = ""
}

// ReconcileVPN 巡检 OpenVPN 连接状态并同步路由/NAT/IPv6 防泄漏规则（由定时协程与 API 触发）。
func (m *Manager) ReconcileVPN() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reconcileVPNAndLocked()
}

// reconcileVPNAndLocked 根据当前 OpenVPN 连接状态协调 tun 设备的默认路由、NAT 与 IPv6 阻断。
func (m *Manager) reconcileVPNAndLocked() {
	connected, dev := false, ""
	if m.vpn != nil {
		connected, dev = m.vpn.Connection()
	}
	m.reconcileVPNLockedWithState(connected, dev)
}

// reconcileVPNLockedWithState 以给定的连接状态/设备名执行协调（便于单元测试注入状态）。
func (m *Manager) reconcileVPNLockedWithState(connected bool, dev string) {
	if !m.vpnRulesActive {
		return
	}
	cfg := m.config.OpenVPN
	cfg.Normalize()
	// 定期刷新域名解析 IP，跟踪 CDN/DNS 变化
	m.refreshVPNDomainIPsLocked(cfg)
	wantDev := ""
	if connected {
		wantDev = strings.TrimSpace(dev)
	}

	if wantDev != m.vpnAppliedDev {
		m.removeVPNDevRulesLocked()
		if wantDev != "" {
			table := strconv.Itoa(m.vpnTable)
			if err := m.runCmd("ip", "route", "replace", "default", "dev", wantDev, "table", table); err != nil {
				log.Printf("设置 OpenVPN 默认路由失败: %v", err)
			}
			m.runCmd("iptables", "-t", "nat", "-A", "POSTROUTING", "-o", wantDev, "-j", "MASQUERADE")
			m.runCmd("iptables", "-I", "FORWARD", "-i", m.vpnLan, "-o", wantDev, "-j", "ACCEPT")
			m.runCmd("iptables", "-I", "FORWARD", "-i", wantDev, "-o", m.vpnLan, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT")
			// 回程放行：tun 回程流量在 mangle 表链首直接 ACCEPT，跳过后续 mwan3/ShellClash 打标，
			// 否则回程包会被重新打上 WAN mark 并路由错出口（或再次落回 VPN 表）。
			m.runCmd("iptables", "-t", "mangle", "-I", vpnChain, "1", "-i", wantDev, "-j", "ACCEPT")
			m.vpnAppliedDev = wantDev
			log.Printf("OpenVPN 已连接：默认路由 -> dev %s（表 %s），已添加 NAT/转发规则", wantDev, table)
		} else if m.vpnTable != 0 {
			// 断开/连接中：保持 unreachable 防止流量回落到主表泄漏
			m.runCmd("ip", "route", "replace", "unreachable", "default", "table", strconv.Itoa(m.vpnTable))
		}
	}

	// IPv6 防泄漏：连接期间丢弃 LAN 转发的 IPv6（路由器公网 IPv6 会让按设备/域名分流的流量绕过 VPN）
	if wantDev != "" && cfg.BlockIPv6 && !m.vpnV6Blocked {
		m.runCmd("ip6tables", "-I", "FORWARD", "-i", m.vpnLan, "-j", "DROP")
		m.vpnV6Blocked = true
		log.Printf("OpenVPN IPv6 防泄漏已启用：丢弃来自 %s 的转发 IPv6", m.vpnLan)
	} else if (wantDev == "" || !cfg.BlockIPv6) && m.vpnV6Blocked {
		m.runCmd("ip6tables", "-D", "FORWARD", "-i", m.vpnLan, "-j", "DROP")
		m.vpnV6Blocked = false
	}
}

// ensureVPNWatchLocked 启动 VPN 连接状态巡检协程（幂等；调用方须持有 m.mu）。
func (m *Manager) ensureVPNWatchLocked() {
	if m.noSysTools || m.vpnWatchStop != nil {
		return
	}
	stop := make(chan struct{})
	m.vpnWatchStop = stop
	go func() {
		t := time.NewTicker(vpnTableWait)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				m.ReconcileVPN()
			}
		}
	}()
}

// stopVPNWatchLocked 停止 VPN 巡检协程（调用方须持有 m.mu）。
func (m *Manager) stopVPNWatchLocked() {
	if m.vpnWatchStop != nil {
		close(m.vpnWatchStop)
		m.vpnWatchStop = nil
	}
}

// OpenVPNStatus 返回 OpenVPN 插件与连接状态快照（供 API / 前端）。
func (m *Manager) OpenVPNStatus(logLines int) openvpn.Status {
	m.mu.RLock()
	cfg := m.config.OpenVPN
	vpn := m.vpn
	m.mu.RUnlock()
	cfg.Normalize()
	if vpn == nil {
		return openvpn.Status{
			Enabled:    cfg.Enabled,
			DataDir:    cfg.DataDirResolved(),
			BinaryPath: cfg.BinaryPathResolved(),
			Logs:       []string{},
		}
	}
	st := vpn.Status(cfg, logLines)
	st.Enabled = cfg.Enabled
	return st
}

// OpenVPNInstall 下载并安装 OpenVPN 插件可执行文件。
func (m *Manager) OpenVPNInstall(ctx context.Context) (string, error) {
	m.mu.RLock()
	cfg := m.config.OpenVPN
	vpn := m.vpn
	m.mu.RUnlock()
	cfg.Normalize()
	if vpn == nil {
		return "", fmt.Errorf("OpenVPN 管理器未初始化")
	}
	path, err := vpn.InstallPlugin(ctx, cfg)
	if err != nil {
		return "", err
	}
	// 若已启用，安装完成后重新完整应用（启动进程并补下发此前因缺插件而未安装的分流规则）
	if cfg.Enabled {
		m.mu.Lock()
		if m.config != nil && m.config.OpenVPN.Enabled {
			if m.vpn == nil {
				m.vpn = openvpn.NewManager()
			}
			m.applyVPNLocked()
		}
		m.mu.Unlock()
	}
	return path, nil
}

// OpenVPNDataDir 返回当前 OpenVPN 数据目录。
func (m *Manager) OpenVPNDataDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cfg := m.config.OpenVPN
	cfg.Normalize()
	return cfg.DataDirResolved()
}

// VPNTableConflict 返回与指定 VPN 路由表编号冲突的 WAN 名（无冲突返回空串）。
func (m *Manager) VPNTableConflict(table int) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for wan, t := range m.wanTable {
		if t == table {
			return wan
		}
	}
	return ""
}

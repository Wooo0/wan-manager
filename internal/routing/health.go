package routing

import (
	"context"
	"log"
	"os/exec"
	"time"
)

// WAN 故障联动：周期性探测各 WAN 网关连通性，健康状态变化时按"主 WAN 优先、
// 备 WAN 兜底"重建链规则（iptables -F 后重建，PREROUTING 跳转保留，窗口极短），
// 避免固定路由在主 WAN 断线时直接丢包。开发环境（无 ping/ipset）跳过探测，视为全在线。

// healthProbeInterval WAN 健康探测间隔。
const healthProbeInterval = 10 * time.Second

// pingHost 探测主机连通性（1 个包，2 秒超时）。
func (m *Manager) pingHost(host string) bool {
	if m.noSysTools {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ping", "-c", "1", "-W", "2", host)
	return cmd.Run() == nil
}

// checkWAN 探测单个 WAN 的连通性（ping 其默认网关；无网关视为在线避免误判）。
func (m *Manager) checkWAN(wan string) bool {
	gw := m.getWANGateway(wan)
	if gw == "" {
		return true
	}
	return m.pingHost(gw)
}

// effectiveWAN 按健康状态选择规则的实际出口：主 WAN 在线用主，否则用备（若配置且在线），
// 两者都不可用回退主 WAN（交给 mwan3 兜底，避免硬编码失效路径）。
// 健康探测未开始或不可用（wanHealth 为空，如开发环境）时视为全部在线，恒用主 WAN。
func (m *Manager) effectiveWAN(primary, backup string) string {
	m.healthMu.Lock()
	defer m.healthMu.Unlock()
	if len(m.wanHealth) == 0 {
		return primary
	}
	if m.wanHealth[primary] {
		return primary
	}
	if backup != "" && m.wanHealth[backup] {
		return backup
	}
	return primary
}

// GetWANHealth 返回各 WAN 的当前健康状态（探测不可用时为空 map）。
func (m *Manager) GetWANHealth() map[string]bool {
	m.healthMu.Lock()
	defer m.healthMu.Unlock()
	cp := make(map[string]bool, len(m.wanHealth))
	for k, v := range m.wanHealth {
		cp[k] = v
	}
	return cp
}

// probeWANHealth 探测全部 WAN 健康状态；有变化则重建链规则。
func (m *Manager) probeWANHealth() {
	if m.noSysTools {
		return
	}
	m.mu.RLock()
	wans := make([]string, 0, len(m.wanTable))
	for wan := range m.wanTable {
		wans = append(wans, wan)
	}
	m.mu.RUnlock()

	health := make(map[string]bool, len(wans))
	for _, wan := range wans {
		health[wan] = m.checkWAN(wan)
	}

	m.healthMu.Lock()
	changed := false
	if len(health) != len(m.wanHealth) {
		changed = true
	} else {
		for k, v := range health {
			if m.wanHealth[k] != v {
				changed = true
				break
			}
		}
	}
	if changed {
		m.wanHealth = health
	}
	m.healthMu.Unlock()

	if changed {
		log.Printf("WAN 健康状态变化: %v", health)
		m.applyHealthAwareRules()
	}
}

// applyHealthAwareRules 按当前健康状态重建 WAN_MANAGER 链（读锁保护，幂等）。
func (m *Manager) applyHealthAwareRules() {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.active {
		return
	}
	if err := m.setupIPTables(); err != nil {
		log.Printf("故障联动重建规则失败: %v", err)
	}
}

// startHealthMonitor 启动 WAN 健康探测（立即探测一次 + 定时循环）。
// 调用方（Start/Reload）已持有 m.mu 写锁，此处不得再获取锁。
func (m *Manager) startHealthMonitor() {
	m.stopHealthMonitor()
	m.healthStopMu.Lock()
	m.healthStop = make(chan struct{})
	stop := m.healthStop
	m.healthStopMu.Unlock()
	go func() {
		m.probeWANHealth()
		t := time.NewTicker(healthProbeInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				m.probeWANHealth()
			}
		}
	}()
}

// stopHealthMonitor 停止健康探测。
func (m *Manager) stopHealthMonitor() {
	m.healthStopMu.Lock()
	defer m.healthStopMu.Unlock()
	if m.healthStop != nil {
		close(m.healthStop)
		m.healthStop = nil
	}
}

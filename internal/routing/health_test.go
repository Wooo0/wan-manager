package routing

import "testing"

func TestEffectiveWAN(t *testing.T) {
	m := NewManager(&RoutingConfig{}, []string{"wan1", "wan2"})

	// 未探测（wanHealth 空）：恒用主 WAN
	if got := m.effectiveWAN("wan1", "wan2"); got != "wan1" {
		t.Fatalf("空健康状态应回退主 WAN，得到 %s", got)
	}

	// 主在线 → 用主
	m.healthMu.Lock()
	m.wanHealth = map[string]bool{"wan1": true, "wan2": true}
	m.healthMu.Unlock()
	if got := m.effectiveWAN("wan1", "wan2"); got != "wan1" {
		t.Fatalf("主在线应走主 WAN，得到 %s", got)
	}

	// 主离线 + 备在线 → 切备
	m.healthMu.Lock()
	m.wanHealth = map[string]bool{"wan1": false, "wan2": true}
	m.healthMu.Unlock()
	if got := m.effectiveWAN("wan1", "wan2"); got != "wan2" {
		t.Fatalf("主离线应切备 WAN，得到 %s", got)
	}

	// 主离线 + 无备份 → 回退主（交给 mwan3 兜底）
	if got := m.effectiveWAN("wan1", ""); got != "wan1" {
		t.Fatalf("无备份应回退主 WAN，得到 %s", got)
	}

	// 主离线 + 备也离线 → 回退主
	m.healthMu.Lock()
	m.wanHealth = map[string]bool{"wan1": false, "wan2": false}
	m.healthMu.Unlock()
	if got := m.effectiveWAN("wan1", "wan2"); got != "wan1" {
		t.Fatalf("主备均离线应回退主 WAN，得到 %s", got)
	}
}

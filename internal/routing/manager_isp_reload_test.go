package routing

import (
	"testing"
)

// TestReloadPreservesISPData 回归测试：SaveRoutingConfig 写文件时会清空 ISP 段，
// 热重载读回的文件配置段为空，Reload 必须自动把启动时加载的段合并回来。
func TestReloadPreservesISPData(t *testing.T) {
	m := NewManager(DefaultRoutingConfig(), []string{"wan1", "wan2"})

	// 模拟启动时加载的段数据（远程/本地快照结果）
	loaded := map[string][]string{
		opTelecom: {"1.1.1.0/24", "2.2.2.0/24"},
		opUnicom:  {"3.3.3.0/24"},
		opMobile:  {"4.4.4.0/24"},
	}
	m.SetISPData(loaded)

	// 模拟热重载：传入一个段为空的配置（等价于 SaveRoutingConfig 清空后再 Load 回的文件配置）
	cfg := DefaultRoutingConfig()
	cfg.Enabled = true
	cfg.ISP.Enabled = true
	cfg.ISP.Telecom = nil
	cfg.ISP.Unicom = nil
	cfg.ISP.Mobile = nil
	// 用户内联的自定义段应保留
	cfg.ISP.Telecom = append(cfg.ISP.Telecom, "9.9.9.0/24")

	if err := m.Reload(cfg); err != nil {
		t.Fatalf("Reload 失败: %v", err)
	}

	got := m.GetConfigCopy()
	if len(got.ISP.Telecom) != 3 { // 9.9.9.0/24 + 1.1.1.0/24 + 2.2.2.0/24
		t.Errorf("Reload 后电信段应合并为 3 条（用户 1 + 加载 2），实际 %d: %v", len(got.ISP.Telecom), got.ISP.Telecom)
	}
	if len(got.ISP.Unicom) != 1 || got.ISP.Unicom[0] != "3.3.3.0/24" {
		t.Errorf("Reload 后联通段应为 1 条 3.3.3.0/24，实际 %v", got.ISP.Unicom)
	}
	if len(got.ISP.Mobile) != 1 || got.ISP.Mobile[0] != "4.4.4.0/24" {
		t.Errorf("Reload 后移动段应为 1 条 4.4.4.0/24，实际 %v", got.ISP.Mobile)
	}
}

// TestReloadNoISPData 未注入段数据时 Reload 不应 panic，且不改变配置。
func TestReloadNoISPData(t *testing.T) {
	m := NewManager(DefaultRoutingConfig(), []string{"wan1"})
	cfg := DefaultRoutingConfig()
	if err := m.Reload(cfg); err != nil {
		t.Fatalf("Reload 失败: %v", err)
	}
}

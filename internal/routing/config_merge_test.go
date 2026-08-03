package routing

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMergeRules(t *testing.T) {
	base := []Rule{
		{Name: "vi-新增规则", Enabled: true, WAN: "wan2"},
		{Name: "公共规则", Enabled: true, WAN: "wan1"},
	}
	override := []Rule{
		{Name: "公共规则", Enabled: true, WAN: "wan2"}, // 同名，以 override 为准
		{Name: "API-新增规则", Enabled: true, WAN: "wan1"},
	}
	merged := mergeRules(base, override)
	if len(merged) != 3 {
		t.Fatalf("期望合并出 3 条规则（2 override + 1 文件独有），得到 %d: %v", len(merged), merged)
	}
	got := map[string]string{}
	for _, r := range merged {
		got[r.Name] = r.WAN
	}
	if got["公共规则"] != "wan2" {
		t.Errorf("同名规则应以 override 为准，得到 wan=%s", got["公共规则"])
	}
	if _, ok := got["vi-新增规则"]; !ok {
		t.Errorf("文件独有规则应被保留")
	}
}

func TestSaveRoutingConfig_MergesExternalEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "routing.toml")

	// 初始配置：一条 API 规则
	cfg := DefaultRoutingConfig()
	cfg.Enabled = true
	cfg.Rules = []Rule{{Name: "api-rule", Enabled: true, WAN: "wan1"}}
	if err := SaveRoutingConfig(path, cfg); err != nil {
		t.Fatalf("初始保存失败: %v", err)
	}

	// 模拟 vi 手动新增一条规则（绕过内存）
	data, _ := os.ReadFile(path)
	edited := string(data) + "\n[[rules]]\nname = \"vi-rule\"\nenabled = true\nwan = \"wan2\"\ntype = \"custom\"\n"
	if err := os.WriteFile(path, []byte(edited), 0o644); err != nil {
		t.Fatalf("模拟 vi 编辑失败: %v", err)
	}

	// 内存配置：API 又改了一条规则（api-rule 改到 wan2）
	cfg2 := DefaultRoutingConfig()
	cfg2.Enabled = true
	cfg2.Rules = []Rule{{Name: "api-rule", Enabled: true, WAN: "wan2"}}

	// API 保存
	if err := SaveRoutingConfig(path, cfg2); err != nil {
		t.Fatalf("保存失败: %v", err)
	}

	// 验证：vi-rule 保留、api-rule 为 wan2
	loaded, err := LoadRoutingConfig(path)
	if err != nil {
		t.Fatalf("重载失败: %v", err)
	}
	got := map[string]string{}
	for _, r := range loaded.Rules {
		got[r.Name] = r.WAN
	}
	if got["vi-rule"] != "wan2" {
		t.Errorf("vi 手动新增的规则应在保存后保留，得到 %v", got)
	}
	if got["api-rule"] != "wan2" {
		t.Errorf("API 修改的规则应以内存为准，得到 wan=%s", got["api-rule"])
	}
}

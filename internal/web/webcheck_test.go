package web

import (
	"strings"
	"testing"
)

func TestIndexHTMLMerge(t *testing.T) {
	data, err := IndexHTML()
	if err != nil {
		t.Fatalf("IndexHTML 失败: %v", err)
	}
	s := string(data)
	if strings.Contains(s, "{{STYLE}}") || strings.Contains(s, "{{JS_") {
		t.Fatalf("存在未替换的占位符:\n%s", s[len(s)-2000:])
	}
	if !strings.Contains(s, "<style>") {
		t.Errorf("缺少 <style>")
	}
	if strings.Count(s, "<script>") != 3 {
		t.Errorf("期望 3 个 script 块，实际 %d", strings.Count(s, "<script>"))
	}
	for _, k := range []string{"loginModal", "setupModal", "securityModal", "ruleModal", "routingToggle", "customRules"} {
		if !strings.Contains(s, k) {
			t.Errorf("页面缺少元素: %s", k)
		}
	}
}

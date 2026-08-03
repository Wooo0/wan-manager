package routing

import (
	"reflect"
	"testing"
)

// TestWANListExcludesIPv6 回归测试：wan_list 只应包含 config.toml [[wan]] 定义的
// IPv4 分流 WAN，不能把 wan6/wan6_2 等 IPv6 逻辑接口带进来。
func TestWANListExcludesIPv6(t *testing.T) {
	// 构造：config.toml 只定义了两个 IPv4 WAN
	m := NewManager(DefaultRoutingConfig(), []string{"wan", "wan_2"})

	got := m.WANList()
	want := []string{"wan", "wan_2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("WANList() = %v, want %v（不应包含 wan6/wan6_2）", got, want)
	}

	// 不变量：列表里不能出现任何 IPv6 接口名
	for _, w := range got {
		if len(w) > 3 && w[len(w)-1] == '6' {
			t.Errorf("WANList() 混入了 IPv6 接口: %q", w)
		}
	}
}

// TestWANListSorted WAN 列表应稳定排序（前端下拉顺序固定）。
func TestWANListSorted(t *testing.T) {
	m := NewManager(DefaultRoutingConfig(), []string{"wan_2", "wan"})
	got := m.WANList()
	want := []string{"wan", "wan_2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("WANList() = %v, want 稳定排序 %v", got, want)
	}
}

package routing

import (
	"strings"
	"testing"
)

func TestLoadMWAN3Config_Ports(t *testing.T) {
	uci := `config rule 'game_tcp'
	option enabled '1'
	option dest_ip '8.8.8.8'
	option proto 'tcp'
	option dest_port '443'
	option use_policy 'wan2_only'

config rule 'game_udp'
	option enabled '1'
	option src_ip '192.168.31.0/24'
	option proto 'udp'
	list src_port '27015'
	list src_port '27016'
	option use_policy 'wan1_only'
`
	cfg, err := LoadMWAN3ConfigFromData([]byte(uci))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(cfg.Rules) != 2 {
		t.Fatalf("期望 2 条规则，得到 %d", len(cfg.Rules))
	}

	r0 := cfg.Rules[0]
	if r0.Dst != "8.8.8.8" || r0.DstPort != "443" || r0.Proto != "tcp" || r0.UsePolicy != "wan2_only" {
		t.Errorf("规则1 解析错误: %+v", r0)
	}

	r1 := cfg.Rules[1]
	if r1.Src != "192.168.31.0/24" || r1.Proto != "udp" {
		t.Errorf("规则2 基础字段错误: %+v", r1)
	}
	if !strings.Contains(r1.SrcPort, "27015") || !strings.Contains(r1.SrcPort, "27016") {
		t.Errorf("规则2 多端口 list 未合并: %q", r1.SrcPort)
	}
	if r1.UsePolicy != "wan1_only" {
		t.Errorf("规则2 策略错误: %+v", r1)
	}
}

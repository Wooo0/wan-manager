package routing

import (
	"bufio"
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// RuleHit 单条规则的命中统计（来自 iptables 计数器）。
type RuleHit struct {
	Name    string `json:"name"`    // 规则标识（--comment 标注；无 comment 用集合名）
	Packets uint64 `json:"packets"` // 命中包数
	Bytes   uint64 `json:"bytes"`   // 命中字节数
}

// hitCommentRe 匹配 iptables -L -v 输出中的 /* comment */ 标注。
var hitCommentRe = regexp.MustCompile(`/\*\s*([^*]+)\s*\*/`)

// ReadRuleHits 读取 WAN_MANAGER 链的包/字节计数，按 --comment 标注映射为规则命中统计。
// 命令不可用/开发环境（noSysTools）返回 nil；解析失败的条目跳过不致命。
func (m *Manager) ReadRuleHits() []RuleHit {
	if m.noSysTools {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "iptables", "-t", "mangle", "-L", "WAN_MANAGER", "-v", "-x", "-n").Output()
	if err != nil {
		return nil
	}

	var hits []RuleHit
	scanner := bufio.NewScanner(strings.NewReader(string(out)))
	for scanner.Scan() {
		line := scanner.Text()
		cm := hitCommentRe.FindStringSubmatch(line)
		if len(cm) < 2 || strings.TrimSpace(cm[1]) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pkts, err1 := strconv.ParseUint(fields[0], 10, 64)
		bytes, err2 := strconv.ParseUint(fields[1], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		hits = append(hits, RuleHit{
			Name:    strings.TrimSpace(cm[1]),
			Packets: pkts,
			Bytes:   bytes,
		})
	}
	return hits
}

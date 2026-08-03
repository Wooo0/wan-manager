package routing

import (
	"fmt"
	"net"
	"strings"
)

// RuleConflict 规则冲突描述（静态检测，不阻止保存，仅提示）。
type RuleConflict struct {
	Type    string   `json:"type"`    // duplicate_name / duplicate_ip / cidr_overlap / cross_wan
	Level   string   `json:"level"`   // error（必然问题）/ warning（依顺序可能失效）
	Message string   `json:"message"`
	Rules   []string `json:"rules"`   // 涉及的规则名
}

// maxOverlapCheckIPs 单条规则参与两两比较的 IP 上限（防大量 CIDR 造成 O(n²) 爆炸）。
const maxOverlapCheckIPs = 50

// CheckRuleConflicts 静态检查一组规则的冲突点。
// 只检测规则的显式 IPs（custom/app），游戏库 CIDR 不参与（规模大且来自外部文件）。
func CheckRuleConflicts(rules []Rule) []RuleConflict {
	var out []RuleConflict

	// 1. 同名规则（enabled 规则同名 = ipset 名冲突，后定义覆盖先定义）
	byName := map[string][]int{}
	for i, r := range rules {
		if !r.Enabled || r.Name == "" {
			continue
		}
		byName[r.Name] = append(byName[r.Name], i)
	}
	for name, idxs := range byName {
		if len(idxs) > 1 {
			names := make([]string, 0, len(idxs))
			for _, i := range idxs {
				names = append(names, rules[i].Name)
			}
			out = append(out, RuleConflict{
				Type:    "duplicate_name",
				Level:   "error",
				Message: fmt.Sprintf("存在 %d 条同名规则「%s」：同名规则共享同一 ipset 集合，后定义的会覆盖先定义的，建议改名", len(idxs), name),
				Rules:   names,
			})
		}
	}

	// 2-4. IP 级检测：收集每条规则的 IP 列表（解析为网段）
	type ruleIPs struct {
		name string
		wan  string
		nets []*net.IPNet
		raw  []string
	}
	var list []ruleIPs
	for _, r := range rules {
		if !r.Enabled || len(r.IPs) == 0 {
			continue
		}
		ri := ruleIPs{name: r.Name, wan: r.WAN}
		for _, ip := range r.IPs {
			ip = strings.TrimSpace(ip)
			if ip == "" {
				continue
			}
			if parsed, ok := parseIPNet(ip); ok {
				ri.nets = append(ri.nets, parsed)
				ri.raw = append(ri.raw, ip)
			}
		}
		if len(ri.nets) > 0 {
			list = append(list, ri)
		}
	}

	// 2. 单规则内重复 IP/CIDR
	for _, ri := range list {
		seen := map[string]bool{}
		for _, ip := range ri.raw {
			if seen[ip] {
				out = append(out, RuleConflict{
					Type:    "duplicate_ip",
					Level:   "warning",
					Message: fmt.Sprintf("规则「%s」中 IP/CIDR %s 重复出现，可清理", ri.name, ip),
					Rules:   []string{ri.name},
				})
			}
			seen[ip] = true
		}
	}

	// 3-4. 跨规则：CIDR 互相包含 / 同一 IP 指向不同 WAN（仅在小规模规则集内做两两比较）
	for i := 0; i < len(list); i++ {
		if len(list[i].nets) > maxOverlapCheckIPs {
			continue
		}
		for j := i + 1; j < len(list); j++ {
			if len(list[j].nets) > maxOverlapCheckIPs {
				continue
			}
			for _, a := range list[i].nets {
				for _, b := range list[j].nets {
					aCoversB := ipNetCovers(a, b)
					bCoversA := ipNetCovers(b, a)
					if !aCoversB && !bCoversA {
						continue
					}
					// 覆盖关系：若目标 WAN 相同，仅是重复命中（无害但冗余）；不同则依顺序只有前一条生效
					if list[i].wan == list[j].wan {
						out = append(out, RuleConflict{
							Type:    "cidr_overlap",
							Level:   "warning",
							Message: fmt.Sprintf("规则「%s」与「%s」的网段存在包含关系（%s ⊇ %s）且指向同一 WAN，靠前者冗余", list[i].name, list[j].name, a.String(), b.String()),
							Rules:   []string{list[i].name, list[j].name},
						})
					} else {
						out = append(out, RuleConflict{
							Type:    "cross_wan",
							Level:   "warning",
							Message: fmt.Sprintf("规则「%s」(%s) 与「%s」(%s) 网段存在包含关系（%s ⊇ %s）：实际只有列表靠前的规则生效，另一条可能永远不命中", list[i].name, list[i].wan, list[j].name, list[j].wan, a.String(), b.String()),
							Rules:   []string{list[i].name, list[j].name},
						})
					}
				}
			}
		}
	}

	return out
}

// parseIPNet 把裸 IP 或 CIDR 解析为网段。
func parseIPNet(s string) (*net.IPNet, bool) {
	if ip := net.ParseIP(s); ip != nil {
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		return &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}, true
	}
	if ip, n, err := net.ParseCIDR(s); err == nil {
		// 保持用户书写的 CIDR；仅当 IP 部分不是网络地址时归一化
		_ = ip
		return n, true
	}
	return nil, false
}

// ipNetCovers 判断 a 是否覆盖 b（a 的网段包含 b 的整个网段）。
func ipNetCovers(a, b *net.IPNet) bool {
	aLen, aBits := a.Mask.Size()
	bLen, bBits := b.Mask.Size()
	if aBits != bBits {
		return false // v4/v6 不互相覆盖
	}
	if aLen > bLen {
		return false // a 比 b 小，不可能覆盖 b
	}
	return a.Contains(b.IP)
}

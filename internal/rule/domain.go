// Package rule 实现规则与探测目标的解析、域名/IP 匹配与选路决策。
//
// 内存策略（需求 3.3）：域名集合不建 map，而是把域名反向后排序存成字符串切片，
// 匹配时二分查找；十万条量级约 4–5 MB，map 会到 10 MB 以上。
package rule

import (
	"sort"
	"strings"
)

// DomainSet 是一个域名集合，支持 mihomo 的几种通配写法：
//
//	example.com / +.example.com  后缀匹配（含自身）
//	.example.com                 仅子域
//	*.example.com                仅一级子域
//	full:example.com             精确
//	keyword:xxx                  子串
//	*                            无点主机名
type DomainSet struct {
	suffix  []string // 反向域名，排序后二分
	subOnly []string // 反向域名，仅子域
	wild    []string // 正向，仅一级子域
	exact   []string // 正向，精确
	keyword []string
	nodot   bool
}

// NormalizeHost 统一大小写并去掉末尾点；非法输入返回空串。
func NormalizeHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return ""
	}
	return host
}

func reverseHost(host string) string {
	b := []byte(host)
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}
	return string(b)
}

// Add 按 3.5 的语法加入一条域名。返回 false 表示语法无效或重复。
func (d *DomainSet) Add(pattern string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	if p == "" {
		return false
	}
	switch {
	case p == "*":
		if d.nodot {
			return false
		}
		d.nodot = true
		return true
	case strings.HasPrefix(p, "full:"):
		v := NormalizeHost(strings.TrimPrefix(p, "full:"))
		if v == "" || contains(d.exact, v) {
			return false
		}
		d.exact = append(d.exact, v)
		return true
	case strings.HasPrefix(p, "keyword:"):
		v := strings.TrimPrefix(p, "keyword:")
		if v == "" || contains(d.keyword, v) {
			return false
		}
		d.keyword = append(d.keyword, v)
		return true
	case strings.HasPrefix(p, "*."):
		v := NormalizeHost(strings.TrimPrefix(p, "*."))
		if v == "" || contains(d.wild, v) {
			return false
		}
		d.wild = append(d.wild, v)
		return true
	case strings.HasPrefix(p, "."):
		v := NormalizeHost(strings.TrimPrefix(p, "."))
		if v == "" || contains(d.subOnly, reverseHost(v)) {
			return false
		}
		d.subOnly = append(d.subOnly, reverseHost(v))
		return true
	case strings.HasPrefix(p, "+."):
		p = strings.TrimPrefix(p, "+.")
		fallthrough
	default:
		v := NormalizeHost(p)
		if v == "" || contains(d.suffix, reverseHost(v)) {
			return false
		}
		d.suffix = append(d.suffix, reverseHost(v))
		return true
	}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Finalize 排序，使匹配可以二分。
func (d *DomainSet) Finalize() {
	sort.Strings(d.suffix)
	sort.Strings(d.subOnly)
	sort.Strings(d.exact)
	sort.Strings(d.wild)
}

// Len 返回条目数，用于预算与告警（关键词超过 5000 条要提示）。
func (d *DomainSet) Len() int {
	return len(d.suffix) + len(d.subOnly) + len(d.wild) + len(d.exact) + len(d.keyword)
}

// KeywordLen 返回关键词条数。
func (d *DomainSet) KeywordLen() int { return len(d.keyword) }

// Match 判断 host 是否命中集合。host 必须是已 Normalize 的域名。
func (d *DomainSet) Match(host string) bool {
	if host == "" {
		return false
	}
	if d.nodot && !strings.Contains(host, ".") {
		return true
	}
	for _, k := range d.keyword {
		if strings.Contains(host, k) {
			return true
		}
	}
	full := host
	// exact 已在 Finalize 里排序，用二分避免每条连接都全量扫描（geosite 的 full 条目可能上万）。
	if i := sort.SearchStrings(d.exact, full); i < len(d.exact) && d.exact[i] == full {
		return true
	}
	rev := reverseHost(host)
	// 后缀匹配：从完整反向域名开始，每轮去掉末尾一段（即正向去掉最左一段），
	// 逐级在反向集合里二分查找。不能只看 SearchStrings 的相邻两项——
	// 中间可能夹着同前缀但更长的条目（如 moc.udiab.www）。
	for key := rev; ; {
		i := sort.SearchStrings(d.suffix, key)
		if i < len(d.suffix) && d.suffix[i] == key {
			return true
		}
		j := strings.LastIndexByte(key, '.')
		if j < 0 {
			break
		}
		key = key[:j]
	}
	// 仅子域：必须比条目多出至少一段，所以从去掉末尾一段后的 key 开始查。
	if j := strings.LastIndexByte(rev, '.'); j >= 0 {
		for key := rev[:j]; ; {
			i := sort.SearchStrings(d.subOnly, key)
			if i < len(d.subOnly) && d.subOnly[i] == key {
				return true
			}
			k := strings.LastIndexByte(key, '.')
			if k < 0 {
				break
			}
			key = key[:k]
		}
	}
	// 一级子域：host = xxx.example.com，且 xxx 不含点
	for _, e := range d.wild {
		suf := "." + e
		if strings.HasSuffix(host, suf) {
			prefix := strings.TrimSuffix(host, suf)
			if prefix != "" && !strings.Contains(prefix, ".") {
				return true
			}
		}
	}
	return false
}

// Empty 表示集合没有任何条目。
func (d *DomainSet) Empty() bool { return d.Len() == 0 }

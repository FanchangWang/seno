package rule

import (
	"net/netip"
	"sort"
)

// IPList 是按区间存的有序 IP 集合：所有前缀展开成 [start, end]，排序后合并重叠，
// 匹配时二分最后一个 start <= ip 的区间再比较 end。
type IPList struct {
	ranges []ipRange
}

type ipRange struct {
	start, end netip.Addr
}

// AddPrefix 加入一个网段。非法或已归零的前缀被忽略。
func (l *IPList) AddPrefix(p netip.Prefix) bool {
	p = p.Masked()
	if !p.IsValid() {
		return false
	}
	start := p.Addr()
	bits := start.BitLen()
	if p.Bits() > bits {
		return false
	}
	// IPv4 与 IPv6 必须分开算末尾地址：netip 的 As16 会把 IPv4 映射成 ::ffff:a.b.c.d，
	// 与 v4 格式的 start 不属于同一地址族，区间比较会失效。
	var end netip.Addr
	if start.Is4() {
		buf := start.As4()
		for i := p.Bits(); i < 32; i++ {
			buf[i/8] |= 1 << (7 - uint(i%8))
		}
		end = netip.AddrFrom4(buf)
	} else {
		buf := start.As16()
		for i := p.Bits(); i < 128; i++ {
			buf[i/8] |= 1 << (7 - uint(i%8))
		}
		end = netip.AddrFrom16(buf)
	}
	l.ranges = append(l.ranges, ipRange{start: start, end: end})
	return true
}

// AddCIDR 解析字符串网段。
func (l *IPList) AddCIDR(s string) bool {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return false
	}
	return l.AddPrefix(p)
}

// Finalize 排序并合并重叠区间；调用后集合才可用于匹配。
func (l *IPList) Finalize() {
	if len(l.ranges) == 0 {
		return
	}
	sort.Slice(l.ranges, func(i, j int) bool { return l.ranges[i].start.Compare(l.ranges[j].start) < 0 })
	merged := l.ranges[:1]
	for _, r := range l.ranges[1:] {
		last := &merged[len(merged)-1]
		if r.start.Compare(last.end) <= 0 || r.start == last.end.Next() {
			if r.end.Compare(last.end) > 0 {
				last.end = r.end
			}
			continue
		}
		merged = append(merged, r)
	}
	l.ranges = merged
}

// Len 返回条目数（合并后）。
func (l *IPList) Len() int { return len(l.ranges) }

// Match 判断 ip 是否落在集合内。
func (l *IPList) Match(ip netip.Addr) bool {
	if len(l.ranges) == 0 || !ip.IsValid() {
		return false
	}
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	i := sort.Search(len(l.ranges), func(i int) bool { return l.ranges[i].start.Compare(ip) > 0 })
	if i == 0 {
		return false
	}
	r := l.ranges[i-1]
	return ip.Compare(r.start) >= 0 && ip.Compare(r.end) <= 0
}

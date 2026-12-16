package dnsx

// fake-ip：把域名映射到 198.18.0.0/16 内的假地址，连接时再反查回域名，
// 让 TUN 模式下域名规则仍然生效（需求 7.2）。

import (
	"fmt"
	"net/netip"
	"sync"
)

// FakeIP 维护 域名 ↔ 假地址 的双向映射，上限 defaultFakeMax 条，超出后淘汰最早的。
type FakeIP struct {
	prefix netip.Prefix

	mu       sync.Mutex
	byDomain map[string]netip.Addr
	byIP     map[netip.Addr]string
	order    []string
	max      int
	next     uint32 // 已分配到的偏移，从 2 开始（.1 留给网关）
}

const defaultFakeMax = 8192

// NewFakeIP 构造映射表；cidr 为空时用 198.18.0.0/16。
func NewFakeIP(cidr string) (*FakeIP, error) {
	if cidr == "" {
		cidr = "198.18.0.0/16"
	}
	p, err := netip.ParsePrefix(cidr)
	if err != nil {
		return nil, fmt.Errorf("fake-ip 网段非法: %w", err)
	}
	if !p.Addr().Is4() {
		return nil, fmt.Errorf("fake-ip 只支持 IPv4 网段，收到 %s", cidr)
	}
	return &FakeIP{
		prefix:   p.Masked(),
		byDomain: map[string]netip.Addr{},
		byIP:     map[netip.Addr]string{},
		max:      defaultFakeMax,
		next:     2,
	}, nil
}

// Contains 判断地址是否落在 fake-ip 网段内。
func (f *FakeIP) Contains(ip netip.Addr) bool {
	if f == nil || !ip.IsValid() {
		return false
	}
	return f.prefix.Contains(ip)
}

// Allocate 返回域名对应的假地址；已有映射时返回同一个。
func (f *FakeIP) Allocate(domain string) netip.Addr {
	if f == nil || domain == "" {
		return netip.Addr{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.byDomain[domain]; ok {
		return a
	}
	base := f.prefix.Addr().As4()
	total := uint32(1) << (32 - f.prefix.Bits())
	for i := uint32(0); i < total; i++ {
		off := f.next
		f.next++
		if f.next >= total {
			f.next = 1
		}
		v := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
		v += off
		var b [4]byte
		b[0], b[1], b[2], b[3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
		ip := netip.AddrFrom4(b)
		if _, used := f.byIP[ip]; !used {
			f.put(domain, ip)
			return ip
		}
	}
	// 网段被占满（65534 个域名）时淘汰最老的一条。
	if len(f.order) > 0 {
		old := f.order[0]
		f.order = f.order[1:]
		if a, ok := f.byDomain[old]; ok {
			delete(f.byIP, a)
			delete(f.byDomain, old)
		}
	}
	ip := f.prefix.Addr()
	f.put(domain, ip)
	return ip
}

func (f *FakeIP) put(domain string, ip netip.Addr) {
	f.byDomain[domain] = ip
	f.byIP[ip] = domain
	f.order = append(f.order, domain)
	for len(f.order) > f.max {
		old := f.order[0]
		f.order = f.order[1:]
		if a, ok := f.byDomain[old]; ok {
			delete(f.byIP, a)
			delete(f.byDomain, old)
		}
	}
}

// Reverse 用假地址反查域名。
func (f *FakeIP) Reverse(ip netip.Addr) (string, bool) {
	if f == nil || !ip.IsValid() {
		return "", false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.byIP[ip]
	return d, ok
}

// Len 返回当前映射条数，供 status 展示。
func (f *FakeIP) Len() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.byDomain)
}

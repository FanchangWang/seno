package rule

// 按需解析（需求 6.3）：只在走到需要 resolve 的 IP 规则时才查 DNS，
// 800ms 超时，结果缓存 10 分钟，上限 4096 条。解析失败视为不匹配，绝不阻塞连接。

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	resolveCacheTTL = 10 * time.Minute
	resolveCacheMax = 4096
)

type cacheEntry struct {
	addrs []netip.Addr
	exp   time.Time
}

// Resolver 是极简 DNS 客户端：只用 UDP 查 A/AAAA，够 geoip 判断使用。
type Resolver struct {
	servers []string
	ipv6    bool
	timeout time.Duration

	mu    sync.Mutex
	cache map[string]cacheEntry

	// dial 用于把 DNS 查询送出去；TUN 模式下必须带直连 mark，
	// 否则查询会被自己的 TUN 接管（需求 7.1）。
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// SetDial 注入底层拨号器（通常是带直连 mark 的 netx.Dialer）。
func (r *Resolver) SetDial(fn func(ctx context.Context, network, addr string) (net.Conn, error)) {
	r.mu.Lock()
	r.dial = fn
	r.mu.Unlock()
}

// NewResolver 构造解析器；servers 为空时退回 223.5.5.5。
func NewResolver(servers []string, ipv6 bool, timeout time.Duration) *Resolver {
	if len(servers) == 0 {
		servers = []string{"223.5.5.5"}
	}
	if timeout <= 0 {
		timeout = 800 * time.Millisecond
	}
	return &Resolver{servers: servers, ipv6: ipv6, timeout: timeout, cache: map[string]cacheEntry{}}
}

// Resolve 返回 host 的第一个 A（或启用 IPv6 时的 AAAA）地址。
func (r *Resolver) Resolve(ctx context.Context, host string) (netip.Addr, error) {
	addrs, err := r.ResolveAll(ctx, host)
	if err != nil {
		return netip.Addr{}, err
	}
	return addrs[0], nil
}

// ResolveAll 返回 host 的全部地址（最多 8 条），供拨号失败时按序重试。
func (r *Resolver) ResolveAll(ctx context.Context, host string) ([]netip.Addr, error) {
	host = NormalizeHost(host)
	if host == "" {
		return nil, errors.New("空域名")
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	r.mu.Lock()
	if e, ok := r.cache[host]; ok && e.exp.After(time.Now()) {
		addrs := append([]netip.Addr(nil), e.addrs...)
		r.mu.Unlock()
		return addrs, nil
	}
	r.mu.Unlock()

	qtype := uint16(1)
	if r.ipv6 {
		qtype = 28
	}
	addrs, err := r.query(ctx, host, qtype)
	if (err != nil || len(addrs) == 0) && qtype == 28 {
		// IPv6 没结果时退回 A，避免 AAAA-only 失败直接判不匹配。
		addrs, err = r.query(ctx, host, 1)
	}
	if err != nil || len(addrs) == 0 {
		if err == nil {
			err = errors.New("DNS 无 A/AAAA 记录")
		}
		return nil, err
	}
	r.mu.Lock()
	if len(r.cache) >= resolveCacheMax {
		now := time.Now()
		for k, v := range r.cache {
			if v.exp.Before(now) {
				delete(r.cache, k)
			}
		}
		if len(r.cache) >= resolveCacheMax {
			r.cache = map[string]cacheEntry{}
		}
	}
	r.cache[host] = cacheEntry{addrs: append([]netip.Addr(nil), addrs...), exp: time.Now().Add(resolveCacheTTL)}
	r.mu.Unlock()
	return addrs, nil
}

func (r *Resolver) query(ctx context.Context, host string, qtype uint16) ([]netip.Addr, error) {
	req := buildQuery(host, qtype)
	var lastErr error
	for _, srv := range r.servers {
		addr := srv
		if _, _, err := net.SplitHostPort(addr); err != nil {
			addr = net.JoinHostPort(srv, "53")
		}
		// 每台服务器各自计时：共用同一个 deadline 会让备用服务器来不及应答。
		qctx, cancel := context.WithTimeout(ctx, r.timeout)
		conn, err := r.dialConn(qctx, "udp", addr)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		_ = conn.SetDeadline(time.Now().Add(r.timeout))
		if _, err := conn.Write(req); err != nil {
			conn.Close()
			cancel()
			lastErr = err
			continue
		}
		buf := make([]byte, 1500)
		n, err := conn.Read(buf)
		conn.Close()
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		addrs, err := parseAddresses(buf[:n])
		if err != nil {
			lastErr = err
			continue
		}
		return addrs, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用 DNS")
	}
	return nil, lastErr
}

// Close 清空缓存。
func (r *Resolver) Close() {
	r.mu.Lock()
	r.cache = map[string]cacheEntry{}
	r.mu.Unlock()
}

// dialConn 优先用注入的拨号器，没有时退回系统默认拨号。
func (r *Resolver) dialConn(ctx context.Context, network, addr string) (net.Conn, error) {
	r.mu.Lock()
	fn := r.dial
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, network, addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

func buildQuery(host string, qtype uint16) []byte {
	buf := make([]byte, 12, 512)
	binary.BigEndian.PutUint16(buf[0:], uint16(rand.Intn(1<<16)))
	binary.BigEndian.PutUint16(buf[4:], 1) // QDCOUNT
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			continue
		}
		buf = append(buf, byte(len(label)))
		buf = append(buf, label...)
	}
	buf = append(buf, 0)
	buf = binary.BigEndian.AppendUint16(buf, qtype)
	buf = binary.BigEndian.AppendUint16(buf, 1) // IN
	return buf
}

// maxResolveAddrs 限制单次解析返回的地址数：拨号只需要几个候选，过多只是浪费。
const maxResolveAddrs = 8

func parseAddresses(msg []byte) ([]netip.Addr, error) {
	if len(msg) < 12 {
		return nil, errors.New("DNS 响应过短")
	}
	qd := int(binary.BigEndian.Uint16(msg[4:]))
	an := int(binary.BigEndian.Uint16(msg[6:]))
	i := 12
	for k := 0; k < qd; k++ {
		ni, err := skipName(msg, i)
		if err != nil {
			return nil, err
		}
		i = ni + 4
		if i > len(msg) {
			return nil, errors.New("DNS 问题段截断")
		}
	}
	var (
		addrs []netip.Addr
		seen  = map[netip.Addr]bool{}
	)
	for k := 0; k < an; k++ {
		ni, err := skipName(msg, i)
		if err != nil {
			return nil, err
		}
		i = ni
		if i+10 > len(msg) {
			return nil, errors.New("DNS 回答段截断")
		}
		typ := binary.BigEndian.Uint16(msg[i:])
		rdlen := int(binary.BigEndian.Uint16(msg[i+8:]))
		i += 10
		if i+rdlen > len(msg) {
			return nil, errors.New("DNS rdata 截断")
		}
		var a netip.Addr
		switch typ {
		case 1:
			if rdlen == 4 {
				a = netip.AddrFrom4([4]byte{msg[i], msg[i+1], msg[i+2], msg[i+3]})
			}
		case 28:
			if rdlen == 16 {
				var b [16]byte
				copy(b[:], msg[i:i+16])
				a = netip.AddrFrom16(b)
			}
		}
		if a.IsValid() && !a.IsUnspecified() && !seen[a] {
			seen[a] = true
			addrs = append(addrs, a)
		}
		i += rdlen
	}
	if len(addrs) == 0 {
		return nil, errors.New("DNS 无 A/AAAA 记录")
	}
	if len(addrs) > maxResolveAddrs {
		addrs = addrs[:maxResolveAddrs]
	}
	return addrs, nil
}

// skipName 处理压缩指针，返回名字之后的偏移。
func skipName(msg []byte, i int) (int, error) {
	for {
		if i >= len(msg) {
			return 0, errors.New("DNS 名字截断")
		}
		l := int(msg[i])
		if l == 0 {
			return i + 1, nil
		}
		if l&0xC0 == 0xC0 {
			if i+2 > len(msg) {
				return 0, errors.New("DNS 指针截断")
			}
			return i + 2, nil
		}
		i += 1 + l
	}
}

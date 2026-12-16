package dnsx

// 直连拨号的域名解析统一走配置里的 DNS 服务器（需求 7.1“本机解析”），
// 不再用系统 DNS——系统 DNS 可能就是被污染的那一个。

import (
	"context"
	"fmt"
	"net"
	"net/netip"
)

// Resolver 是解析器需要的最小能力，rule.Resolver 满足这个接口。
type Resolver interface {
	Resolve(ctx context.Context, host string) (netip.Addr, error)
}

// ResolvingDialer 先解析域名再用结果拨号。
type ResolvingDialer struct {
	Net      *net.Dialer
	Resolver Resolver
}

// DialContext 实现 net.Dialer 的用法；IP 目标原样透传。
func (d *ResolvingDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	netd := d.Net
	if netd == nil {
		netd = &net.Dialer{}
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || d.Resolver == nil {
		return netd.DialContext(ctx, network, addr)
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return netd.DialContext(ctx, network, addr)
	}
	a, err := d.Resolver.Resolve(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("解析 %s 失败: %w", host, err)
	}
	return netd.DialContext(ctx, network, net.JoinHostPort(a.String(), port))
}

// Package netx 负责底层拨号。
// 关键点：所有直连流量都要打 TUN 绕行标记（Linux 上是 SO_MARK + 独立路由表），
// 否则 TUN 接管默认路由后，直连出站会被自己重新抓回 TUN，形成环路。
package netx

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

// Bypass 是"直连出站如何绕开 TUN"的平台抽象。
// Windows 没有 TUN，也不需要打标，对应实现是空操作。
type Bypass interface {
	// Name 用于启动日志，方便确认当前生效的实现。
	Name() string
	// Control 在 connect 前对 socket 做平台相关处理。
	Control(network, address string, c syscall.RawConn) error
	// Setup 在进程启动时准备路由/表；可以在非 Linux 上什么也不做。
	Setup(log *slog.Logger) error
	// Teardown 清理 Setup 创建的规则。
	Teardown()
}

// Dialer 是带 Bypass 的 TCP 拨号器。
type Dialer struct {
	base   *net.Dialer
	bypass Bypass
	// resolver 非空时，域名目标先走项目配置的 DNS 解析，再拨号。
	resolver Lookup
}

// Lookup 是拨号器需要的解析能力，rule.Engine 满足这个接口。
type Lookup interface {
	Resolve(ctx context.Context, host string) (netip.Addr, error)
}

// MultiLookup 是可选的"解析全部地址"能力；实现了就按序重试，首个失败不再直接报错。
type MultiLookup interface {
	ResolveAll(ctx context.Context, host string) ([]netip.Addr, error)
}

// maxAddrTries 限制同一域名的地址重试次数。
const maxAddrTries = 3

// SetResolver 注入解析器；必须在开始服务前调用。
func (d *Dialer) SetResolver(r Lookup) { d.resolver = r }

// NewDialer 构造拨号器；timeout<=0 时用 10s。
func NewDialer(bypass Bypass, timeout time.Duration) *Dialer {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	if bypass != nil {
		d.Control = bypass.Control
	}
	return &Dialer{base: d, bypass: bypass}
}

func (d *Dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if d.resolver == nil || !strings.HasPrefix(network, "tcp") {
		return d.base.DialContext(ctx, network, addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return d.base.DialContext(ctx, network, addr)
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return d.base.DialContext(ctx, network, addr)
	}
	a, err := d.resolver.Resolve(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("解析 %s 失败: %w", host, err)
	}
	addrs := []netip.Addr{a}
	if ml, ok := d.resolver.(MultiLookup); ok {
		if list, err := ml.ResolveAll(ctx, host); err == nil && len(list) > 0 {
			addrs = list
		}
	}
	if len(addrs) > maxAddrTries {
		addrs = addrs[:maxAddrTries]
	}
	var lastErr error
	for i, addr := range addrs {
		actx := ctx
		cancel := func() {}
		if i > 0 {
			// 首个地址用完整超时（慢站点直连可能本来就要几秒），后续地址各给 5s。
			if _, has := ctx.Deadline(); !has {
				actx, cancel = context.WithTimeout(ctx, 5*time.Second)
			}
		}
		conn, err := d.base.DialContext(actx, network, net.JoinHostPort(addr.String(), port))
		cancel()
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("连接 %s 失败（已试 %d 个地址）: %w", host, len(addrs), lastErr)
}

// Dial 是 DialContext 的便捷封装，供不掌握 context 的调用点使用。
//
// 必须走 DialContext，不能直接 d.base.Dial：节点服务器写成域名时（订阅里很常见），
// 直连 base 会拿系统 DNS 解析，绕开项目配置的 DNS 与 fake-ip 反查，
// 表现为"面板里配了 DNS 却仍在泄露系统解析"。
func (d *Dialer) Dial(network, addr string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, addr)
}

// ListenPacket 创建同样打了绕行标记的 UDP socket。
// QUIC 类出站（hysteria / hysteria2）必须走这里：如果直接 ListenUDP，
// 节点握手包会被自己的 TUN 抓回去，表现为 "no recent network activity" 超时。
func (d *Dialer) ListenPacket(ctx context.Context, network, laddr string) (net.PacketConn, error) {
	lc := net.ListenConfig{}
	if d.bypass != nil {
		lc.Control = d.bypass.Control
	}
	return lc.ListenPacket(ctx, network, laddr)
}

// Bypass 返回底层实现，便于启动期调用 Setup。
func (d *Dialer) Bypass() Bypass { return d.bypass }

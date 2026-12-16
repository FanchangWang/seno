//go:build linux || windows

// Package tun 负责 TUN 接入（需求 7.4）：sing-tun + gvisor 协议栈，
// 只接管 TCP 与 UDP/53；其他 UDP 丢弃并计数。
//
// 设备本身、地址与路由的落地由 sing-tun 按平台实现：
// Linux 走 /dev/net/tun，Windows 走 wintun（DLL 已内嵌，不需要额外文件）。
// 平台差异集中在三处：权限检查、fake-ip 路由、残留路由清理，见 tun_route_*.go。
// 其他平台由 tun_stub.go 提供"直接报错"的实现。
package tun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	singtun "github.com/metacubex/sing-tun"
	"github.com/metacubex/sing/common/buf"
	"github.com/metacubex/sing/common/logger"
	M "github.com/metacubex/sing/common/metadata"
	N "github.com/metacubex/sing/common/network"

	"github.com/FanchangWang/seno/internal/config"
)

// DialFunc 与 runtime 的选路入口一致，TUN 抓到的连接交给它。
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// DNSFunc 处理一条 53 端口的 UDP 载荷，返回响应；ok=false 表示丢弃。
type DNSFunc func(query []byte) ([]byte, bool)

// Options 是启动 TUN 需要的依赖。
type Options struct {
	Cfg      config.TUN
	FakeCIDR string
	Dial     DialFunc
	DNS      DNSFunc
	Log      *slog.Logger
	// EnableIPv6 与 dns.enable_ipv6 同步：开启时 TUN 配置 IPv6 地址（需求 7.3）。
	EnableIPv6 bool
}

// Supported 表示当前构建在这台机器上能不能真的起 TUN：既要平台支持，
// 也要构建里带上了协议栈。配置里的开关原样保留，由这一层决定做不做得到。
func Supported() bool { return Reason() == "" }

// Reason 返回"现在起不了 TUN"的原因；能起时返回空串。
// 面板和启动日志都直接引用这句话，避免各处各写一套说法。
func Reason() string {
	if !stackBuilt {
		return "这次构建没有带上 TUN 协议栈，需要用 -tags with_gvisor 重新编译"
	}
	if err := checkPlatform(); err != nil {
		return err.Error()
	}
	return ""
}

// Device 是已启动的 TUN 接口与协议栈。
type Device struct {
	tun       singtun.Tun
	stack     singtun.Stack
	h         *handler
	name      string
	fakeRoute string
	log       *slog.Logger
}

// Start 创建 TUN 设备、配置地址与路由，然后启动 gvisor 协议栈。
func Start(ctx context.Context, opts Options) (*Device, error) {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	if opts.Dial == nil {
		return nil, errors.New("TUN 缺少选路入口")
	}
	if err := checkPlatform(); err != nil {
		return nil, err
	}
	cidr := opts.FakeCIDR
	if cidr == "" {
		cidr = "198.18.0.0/16"
	}
	fakePrefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return nil, fmt.Errorf("fake_ip_range 非法: %w", err)
	}
	fakePrefix = fakePrefix.Masked()

	// TUN 自身地址必须与 fake-ip 网段分开：同网段会让内核把 fake-ip 当成直连邻居，
	// 连接在进协议栈之前就被拒绝。默认 198.19.0.1/30。
	tunAddr := opts.Cfg.Address
	if tunAddr == "" {
		tunAddr = "198.19.0.1/30"
	}
	addrPrefix, err := netip.ParsePrefix(tunAddr)
	if err != nil {
		return nil, fmt.Errorf("tun.address 非法: %w", err)
	}
	// 地址本身保留（198.19.0.1），只有网段判断用 masked 结果；
	// 直接用 masked 会把 .0 网络地址配给设备。
	gw := addrPrefix.Addr()
	if fakePrefix.Contains(gw) {
		return nil, fmt.Errorf("tun.address %s 不能落在 fake_ip_range %s 内", tunAddr, cidr)
	}

	name := opts.Cfg.Name
	if name == "" {
		name = "seno0"
	}
	mtu := opts.Cfg.MTU
	if mtu <= 0 {
		mtu = 1500
	}

	tunOpts := singtun.Options{
		Name:         name,
		MTU:          uint32(mtu),
		Inet4Address: []netip.Prefix{addrPrefix},
		AutoRoute:    opts.Cfg.AutoRoute,
		// Linux：DNS 由本机 dnsx.Server 提供，TUN 内不做 53 处理。
		// Windows：系统解析必须被导进 TUN，否则 fake-ip 拿不到答案——
		// 把适配器 DNS 指到 TUN 自身地址，53 由 handler 交给 dnsx。
		DNSMode:            dnsMode(opts.Cfg.AutoRoute),
		DNSServers:         dnsServers(gw),
		IPRoute2TableIndex: singtun.DefaultIPRoute2TableIndex,
		IPRoute2RuleIndex:  singtun.DefaultIPRoute2RuleIndex,
		Logger:             logger.NOP(),
	}
	// enable_ipv6 开启时给 TUN 配 IPv6 地址；IPv6 目标是真实地址，不走 fake-ip。
	if opts.EnableIPv6 {
		v6 := opts.Cfg.Address6
		if v6 == "" {
			v6 = "fd00::1/126"
		}
		addr6, err := netip.ParsePrefix(v6)
		if err != nil {
			return nil, fmt.Errorf("tun.address6 非法: %w", err)
		}
		tunOpts.Inet6Address = []netip.Prefix{addr6}
		log.Info("TUN 启用 IPv6", "addr6", addr6.String())
	}

	// 上一轮进程如果被强杀，残留的默认路由会指向已经不存在的 TUN 设备，整机直接断网。
	// Linux 清 ip rule，Windows 清 0/0 路由。
	cleanupStale(name, log)

	dev, err := singtun.New(tunOpts)
	if err != nil {
		return nil, fmt.Errorf("创建 TUN 设备 %s: %w", name, err)
	}

	stackType := opts.Cfg.Stack
	if stackType == "" {
		stackType = "gvisor"
	}
	h := &handler{dial: opts.Dial, dns: opts.DNS, log: log}
	h.write = func(p []byte) error {
		_, err := dev.Write(p)
		return err
	}
	st, err := singtun.NewStack(stackType, singtun.StackOptions{
		Context:     ctx,
		Tun:         dev,
		TunOptions:  tunOpts,
		Handler:     h,
		Logger:      logger.NOP(),
		UDPTimeout:  5 * time.Minute,
		ICMPTimeout: 10 * time.Second,
	})
	if err != nil {
		_ = dev.Close()
		return nil, fmt.Errorf("创建 %s 协议栈: %w", stackType, err)
	}
	if err := st.Start(); err != nil {
		_ = dev.Close()
		return nil, fmt.Errorf("启动 %s 协议栈: %w", stackType, err)
	}
	log.Info("TUN 已启动", "name", name, "addr", gw.String(), "stack", stackType, "mtu", mtu, "auto_route", opts.Cfg.AutoRoute)

	// fake-ip 网段整体指向 TUN：auto_route 会接管默认路由，这里再显式加一条，
	// 保证非 auto_route 或默认路由被其它进程改写时 fake-ip 仍然生效。
	if err := addRoute(fakePrefix.String(), name); err != nil {
		log.Warn("fake-ip 路由添加失败，fake-ip 可能无法进入 TUN", "cidr", fakePrefix.String(), "err", err)
	}
	return &Device{tun: dev, stack: st, h: h, name: name, fakeRoute: fakePrefix.String(), log: log}, nil
}

// addRoute 让 fake-ip 网段走 TUN 设备（幂等），按平台实现。
// DroppedUDP 返回被丢弃的非 DNS UDP 包数量。
func (d *Device) DroppedUDP() int64 { return d.h.dropped.Load() }

// Stats 返回 TUN 侧的计数：TCP 连接数、UDP 包数、丢弃的 UDP 包数。
func (d *Device) Stats() (tcp, udp, dropped int64) {
	return d.h.tcpTotal.Load(), d.h.udpTotal.Load(), d.h.dropped.Load()
}

// Close 关停协议栈与设备。
func (d *Device) Close() error {
	var errs []error
	if d.fakeRoute != "" {
		delRoute(d.fakeRoute, d.name)
	}
	if d.stack != nil {
		errs = append(errs, d.stack.Close())
	}
	if d.tun != nil {
		errs = append(errs, d.tun.Close())
	}
	// 设备层会回滚 auto_route，但版本升级或强杀场景下会漏，
	// 残留的规则会让默认路由继续指向已消失的 TUN，因此再兜底清一次。
	cleanupStale(d.name, d.log)
	return errors.Join(errs...)
}

type handler struct {
	dial     DialFunc
	dns      DNSFunc
	log      *slog.Logger
	dropped  atomic.Int64
	udpTotal atomic.Int64
	tcpTotal atomic.Int64
	// write 把 IPv4 报文写回 TUN；协议栈启动后由 Start 注入。
	write func([]byte) error
}

// PrepareConnection 只在 ICMP 直连路由时被调用；第一版不透传 ICMP，直接返回 nil。
func (h *handler) PrepareConnection(string, M.Socksaddr, M.Socksaddr, singtun.DirectRouteContext, time.Duration) (singtun.DirectRouteDestination, error) {
	return nil, nil
}

// NewConnection 处理一条 TCP 连接：把 TUN 侧连接与选路后的出站连接对接。
func (h *handler) NewConnection(ctx context.Context, conn net.Conn, metadata M.Metadata) error {
	h.tcpTotal.Add(1)
	target := metadata.Destination.String()
	h.log.Debug("TUN TCP 连接", "target", target, "src", metadata.Source.String())
	out, err := h.dial(ctx, "tcp", target)
	if err != nil {
		h.log.Debug("TUN 连接未建立", "target", target, "err", err)
		return err
	}
	defer out.Close()
	defer conn.Close()
	pipe(conn, out)
	return nil
}

// NewPacket 处理 UDP：只应答 53 端口（交给本机 dnsx），其余丢弃并回 ICMP 端口不可达。
// 第一版不转发 UDP（需求 7.4），回 ICMP 是为了让上层应用立刻失败而不是干等超时。
func (h *handler) NewPacket(ctx context.Context, key netip.AddrPort, buffer *buf.Buffer, metadata M.Metadata, init func(N.PacketConn) N.PacketWriter) {
	defer buffer.Release()
	h.udpTotal.Add(1)
	src := metadata.Source
	dst := metadata.Destination
	srcAP := netip.AddrPortFrom(src.Addr.Unmap(), src.Port)
	dstAP := netip.AddrPortFrom(dst.Addr.Unmap(), dst.Port)
	if dst.Port == 53 && h.dns != nil && dst.Addr.IsValid() && src.Addr.IsValid() {
		if resp, ok := h.dns(buffer.Bytes()); ok && len(resp) > 0 {
			if err := h.writePacket(buildUDP(dstAP, srcAP, resp)); err == nil {
				return
			}
		}
	}
	h.dropped.Add(1)
	h.log.Debug("TUN 丢弃 UDP", "dst", dst.String(), "src", src.String())
	innerLen := 20 + 8 + buffer.Len()
	err := h.writePacket(buildICMPUnreachable(srcAP, dstAP, innerLen))
	if err != nil {
		h.log.Debug("TUN 回写 ICMP 失败", "dst", dst.String(), "err", err)
	}
}

// writePacket 把构造好的 IPv4 报文写回 TUN；write 尚未注入或报文为空时忽略。
func (h *handler) writePacket(pkt []byte) error {
	if len(pkt) == 0 || h.write == nil {
		return nil
	}
	return h.write(pkt)
}

// NewError 实现 sing 的错误回调，避免协议栈内部错误把进程带崩。
func (h *handler) NewError(ctx context.Context, err error) {
	if err == nil {
		return
	}
	h.log.Debug("TUN 协议栈错误", "err", err)
}

// pipe 双向转发，任一侧结束后半关闭另一侧。
func pipe(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
}

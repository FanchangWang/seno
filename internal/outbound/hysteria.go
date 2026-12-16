// hysteria（v1）出站：使用移植自 mihomo 的 hy1 客户端（见 internal/outbound/hy1）。
// v1 与 v2 是不同协议，采集到 "hysteria" 类型时走这里。
package outbound

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	"github.com/FanchangWang/seno/internal/outbound/hy1/congestion"
	"github.com/FanchangWang/seno/internal/outbound/hy1/core"
	"github.com/FanchangWang/seno/internal/outbound/hy1/obfs"
	"github.com/FanchangWang/seno/internal/outbound/hy1/transport"
	"github.com/FanchangWang/seno/internal/outbound/hy1/utils"
	"github.com/apernet/quic-go"
	quicc "github.com/apernet/quic-go/congestion"
)

type hysteria struct {
	n    *model.Node
	dial *netx.Dialer

	mu     sync.Mutex
	client *core.Client
	hd     *hyPacketDialer
}

func NewHysteria(n *model.Node, dial *netx.Dialer) (Outbound, error) {
	if n.Transport != nil {
		switch strings.ToLower(n.Transport.Type) {
		case "", "udp":
		default:
			return nil, fmt.Errorf("%w: hysteria transport=%s", ErrUnsupportedFeature, n.Transport.Type)
		}
	}
	return &hysteria{n: n, dial: dial, hd: &hyPacketDialer{dial: dial}}, nil
}

func (h *hysteria) SupportsUDP() bool { return false }

func (h *hysteria) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.client != nil {
		err := h.client.Close()
		h.client = nil
		return err
	}
	return nil
}

func (h *hysteria) auth() []byte {
	if h.n.Auth != "" {
		return []byte(h.n.Auth)
	}
	if h.n.AuthStr != "" {
		return []byte(h.n.AuthStr)
	}
	return []byte(h.n.Password)
}

func (h *hysteria) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := parsePort(portStr)
	if err != nil {
		return nil, err
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.client == nil {
		c, err := h.connect()
		if err != nil {
			return nil, err
		}
		h.client = c
	}
	return h.client.DialTCP(host, uint16(port), h.hd)
}

func (h *hysteria) connect() (*core.Client, error) {
	sni := h.n.SNI
	if h.n.TLS != nil && h.n.TLS.SNI != "" {
		sni = h.n.TLS.SNI
	}
	if sni == "" {
		sni = h.n.Server
	}
	// ALPN 以节点配置为准：免费源里大量 hy1 节点写的是 alpn: [h3]，
	// 硬编码 "hysteria" 会被服务端以 no_application_protocol 直接拒绝。
	alpn := h.n.ALPN
	if len(alpn) == 0 && h.n.TLS != nil {
		alpn = h.n.TLS.ALPN
	}
	if len(alpn) == 0 {
		alpn = []string{"hysteria"}
	}
	tlsCfg := &tls.Config{
		ServerName:         sni,
		InsecureSkipVerify: h.n.Insecure || (h.n.TLS != nil && h.n.TLS.Insecure),
		NextProtos:         alpn,
	}
	quicCfg := &quic.Config{
		MaxIdleTimeout:  30 * time.Second,
		KeepAlivePeriod: 10 * time.Second,
	}

	var obfuscator obfs.Obfuscator
	var obfsPw string
	if strings.EqualFold(h.n.Obfs, "obfs") {
		obfsPw = h.n.ObfsHost
		if obfsPw == "" {
			obfsPw = h.n.Password
		}
		if obfsPw != "" {
			obfuscator = obfs.NewXPlusObfuscator([]byte(obfsPw))
		}
	}

	up := uint64(h.n.UpMbps) * 1024 * 1024 / 8
	down := uint64(h.n.DownMbps) * 1024 * 1024 / 8
	var factory core.CongestionFactory
	if up > 0 || down > 0 {
		ref := up
		if ref == 0 {
			ref = down
		}
		factory = func(uint64) quicc.CongestionControl { return congestion.NewBrutalSender(quicc.ByteCount(ref)) }
	}

	serverAddr := net.JoinHostPort(h.n.Server, fmt.Sprint(h.n.Port))
	if ip := net.ParseIP(h.n.Server); ip != nil && ip.To4() == nil && !netx.IPv6Usable() {
		return nil, fmt.Errorf("本机没有 IPv6 出口，跳过 IPv6 节点 %s", h.n.Server)
	}
	ct := &transport.ClientTransport{}
	return core.NewClient(serverAddr, "", "udp", h.auth(), tlsCfg, quicCfg, ct, up, down, factory, obfuscator, 0, false)
}

// hyPacketDialer 把项目的直连拨号器适配成 hy1 需要的 PacketDialer。
type hyPacketDialer struct {
	dial *netx.Dialer
}

func (d *hyPacketDialer) ListenPacket(rAddr net.Addr) (net.PacketConn, error) {
	// 与 hysteria2 一致：走项目拨号器，TUN 模式下打绕行标记；
	// 目标是 IPv6 时显式用 udp6，避免双栈 socket 绑成 v4 发不出 v6。
	if d.dial != nil {
		network := "udp"
		if ua, ok := rAddr.(*net.UDPAddr); ok && ua.IP != nil && ua.IP.To4() == nil {
			network = "udp6"
		}
		return d.dial.ListenPacket(context.Background(), network, "")
	}
	return net.ListenUDP("udp", nil)
}

func (d *hyPacketDialer) Context() context.Context { return context.Background() }

func (d *hyPacketDialer) RemoteAddr(host string) (net.Addr, error) {
	addr, err := net.ResolveUDPAddr("udp", host)
	if err != nil {
		return nil, err
	}
	return addr, nil
}

var _ utils.PacketDialer = (*hyPacketDialer)(nil)

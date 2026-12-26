// hysteria2 出站：直接用官方 apernet/hysteria core v2 客户端，
// 只接 TCP 转发（本期不做 UDP），并支持 salamander 混淆。
package outbound

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"strings"
	"sync"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	hyclient "github.com/apernet/hysteria/core/v2/client"
	"golang.org/x/crypto/blake2b"
)

type hysteria2 struct {
	n    *model.Node
	dial *netx.Dialer
	obfs *salamander

	mu     sync.Mutex
	client hyclient.Client
}

func NewHysteria2(n *model.Node, dial *netx.Dialer) (Outbound, error) {
	if n.Transport != nil {
		switch strings.ToLower(n.Transport.Type) {
		case "", "tcp", "udp":
		default:
			return nil, fmt.Errorf("%w: hysteria2 transport=%s", ErrUnsupportedFeature, n.Transport.Type)
		}
	}
	h := &hysteria2{n: n, dial: dial}
	if strings.EqualFold(n.Obfs, "salamander") {
		pw := n.ObfsHost
		if pw == "" {
			pw = n.Password
		}
		if pw == "" {
			return nil, fmt.Errorf("hysteria2 salamander 混淆缺少密码")
		}
		ob, err := newSalamander(pw)
		if err != nil {
			return nil, err
		}
		h.obfs = ob
	}
	return h, nil
}

func (h *hysteria2) SupportsUDP() bool { return false }

func (h *hysteria2) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.client != nil {
		err := h.client.Close()
		h.client = nil
		return err
	}
	return nil
}

func (h *hysteria2) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	h.mu.Lock()
	if h.client == nil {
		c, err := h.connect()
		if err != nil {
			h.mu.Unlock()
			return nil, err
		}
		h.client = c
	}
	client := h.client
	h.mu.Unlock()
	return client.TCP(addr)
}

func (h *hysteria2) auth() string {
	if h.n.Auth != "" {
		return h.n.Auth
	}
	if h.n.AuthStr != "" {
		return h.n.AuthStr
	}
	return h.n.Password
}

func (h *hysteria2) sni() string {
	if h.n.TLS != nil && h.n.TLS.SNI != "" {
		return h.n.TLS.SNI
	}
	if h.n.SNI != "" {
		return h.n.SNI
	}
	return h.n.Server
}

func (h *hysteria2) insecure() bool {
	return h.n.Insecure || (h.n.TLS != nil && h.n.TLS.Insecure)
}

// connect 构造可重连客户端：QUIC 连接被空闲回收后，下一次 TCP 会自动重建，
// 不必等 runtime 淘汰缓存出站。lazy=true 让首次拨号才做 DNS 解析与握手。
func (h *hysteria2) connect() (hyclient.Client, error) {
	return hyclient.NewReconnectableClient(h.buildConfig, nil, true)
}

// buildConfig 每次（重）连前调用：域名节点在这里重新解析，避免缓存旧 IP。
func (h *hysteria2) buildConfig() (*hyclient.Config, error) {
	addr := &net.UDPAddr{IP: net.ParseIP(h.n.Server), Port: h.n.Port}
	if addr.IP == nil {
		// 域名：交给 netx 的自建解析，避免依赖系统 DNS 的劫持。
		ips, err := net.DefaultResolver.LookupHost(context.Background(), h.n.Server)
		if err != nil || len(ips) == 0 {
			return nil, fmt.Errorf("解析 hysteria2 服务器失败: %v", err)
		}
		addr = &net.UDPAddr{IP: net.ParseIP(ips[0]), Port: h.n.Port}
	}
	if addr.IP != nil && addr.IP.To4() == nil && !netx.IPv6Usable() {
		return nil, fmt.Errorf("本机没有 IPv6 出口，跳过 IPv6 节点 %s", h.n.Server)
	}
	cfg := &hyclient.Config{
		ConnFactory: &hyConnFactory{n: h.n, dial: h.dial, addr: addr, obfs: h.obfs},
		ServerAddr:  addr,
		Auth:        h.auth(),
		TLSConfig: hyclient.TLSConfig{
			ServerName:         h.sni(),
			InsecureSkipVerify: h.insecure(),
		},
		QUICConfig: hyclient.QUICConfig{},
	}
	if h.n.UpMbps > 0 || h.n.DownMbps > 0 {
		cfg.BandwidthConfig = hyclient.BandwidthConfig{
			MaxTx: uint64(h.n.UpMbps) * 1024 * 1024 / 8,
			MaxRx: uint64(h.n.DownMbps) * 1024 * 1024 / 8,
		}
		cfg.CongestionConfig = hyclient.CongestionConfig{Type: "brutal"}
	}
	return cfg, nil
}

// hyConnFactory 给官方客户端提供 UDP socket，可在其上叠加 salamander 混淆。
type hyConnFactory struct {
	n    *model.Node
	dial *netx.Dialer
	addr *net.UDPAddr
	obfs *salamander
}

func (f *hyConnFactory) New(addr net.Addr) (net.PacketConn, error) {
	// 必须用项目拨号器创建 socket：TUN 模式下要打 SO_MARK 走物理网卡，
	// 否则 QUIC 握手包会被自己的 TUN 抓走丢弃，表现为连接一直超时。
	// 节点是 IPv6 地址时必须显式用 udp6，否则双栈 socket 发不出 v6 报文。
	network := "udp"
	if ua, ok := addr.(*net.UDPAddr); ok && ua.IP != nil && ua.IP.To4() == nil {
		network = "udp6"
	}
	pc, err := f.dial.ListenPacket(context.Background(), network, "")
	if err != nil {
		return nil, err
	}
	// 官方客户端只用这一个对端，用定长包装免去每次 WriteTo 传地址。
	wrapped := net.PacketConn(&singlePeerConn{PacketConn: pc, peer: f.addr})
	if f.obfs != nil {
		wrapped = &obfsPacketConn{PacketConn: pc, obfs: f.obfs}
	}
	return wrapped, nil
}

// ---- salamander 混淆 ----
// 规则（与官方 extras/obfs 一致）：每包前 8 字节随机 salt，
// 正文与 BLAKE2b-256(PSK||salt) 的结果按字节循环异或。

type salamander struct {
	psk []byte
}

func newSalamander(password string) (*salamander, error) {
	if len(password) < 4 {
		return nil, fmt.Errorf("salamander 密码至少 4 字节")
	}
	return &salamander{psk: []byte(password)}, nil
}

func (s *salamander) key(salt []byte) [32]byte {
	buf := make([]byte, 0, len(s.psk)+8)
	buf = append(buf, s.psk...)
	buf = append(buf, salt...)
	return blake2b.Sum256(buf)
}

func (s *salamander) seal(p []byte) []byte {
	out := make([]byte, 8+len(p))
	rand.Read(out[:8])
	k := s.key(out[:8])
	for i, c := range p {
		out[8+i] = c ^ k[i%32]
	}
	return out
}

func (s *salamander) open(p []byte) ([]byte, error) {
	if len(p) <= 8 {
		return nil, fmt.Errorf("salamander 包过短")
	}
	k := s.key(p[:8])
	out := make([]byte, len(p)-8)
	for i, c := range p[8:] {
		out[i] = c ^ k[i%32]
	}
	return out, nil
}

type singlePeerConn struct {
	net.PacketConn
	peer net.Addr
}

func (c *singlePeerConn) WriteTo(p []byte, _ net.Addr) (int, error) {
	return c.PacketConn.WriteTo(p, c.peer)
}

func (c *singlePeerConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, _, err := c.PacketConn.ReadFrom(p)
	return n, c.peer, err
}

type obfsPacketConn struct {
	net.PacketConn
	obfs *salamander
}

func (c *obfsPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	sealed := c.obfs.seal(p)
	n, err := c.PacketConn.WriteTo(sealed, addr)
	if err != nil {
		return 0, err
	}
	if n < 8 {
		return 0, nil
	}
	return n - 8, nil
}

func (c *obfsPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	buf := make([]byte, 65535)
	n, addr, err := c.PacketConn.ReadFrom(buf)
	if err != nil {
		return 0, addr, err
	}
	plain, err := c.obfs.open(buf[:n])
	if err != nil {
		return 0, addr, err
	}
	cp := copy(p, plain)
	return cp, addr, nil
}

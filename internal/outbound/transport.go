package outbound

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
)

// connFactory 生成到节点服务器的底层连接（TCP，必要时套 TLS / WebSocket）。
type connFactory struct {
	n    *model.Node
	dial *netx.Dialer
}

func newConnFactory(n *model.Node, dial *netx.Dialer) *connFactory {
	return &connFactory{n: n, dial: dial}
}

func (f *connFactory) serverAddr() string {
	return net.JoinHostPort(f.n.Server, strconv.Itoa(f.n.Port))
}

// Dial 建立底层连接并按节点配置套上 TLS / WS。
// plainTLS 用于 hysteria2 之类"一定带 TLS 但走自己握手"的协议，传 false 表示不要套 TLS。
func (f *connFactory) Dial(ctx context.Context, plain bool) (net.Conn, error) {
	c, err := f.dial.DialContext(ctx, "tcp", f.serverAddr())
	if err != nil {
		return nil, err
	}
	c, err = f.applyTLS(ctx, c, plain)
	if err != nil {
		c.Close()
		return nil, err
	}
	if tr := f.n.Transport; tr != nil && tr.Type != "" {
		switch strings.ToLower(tr.Type) {
		case "", "tcp", "raw", "none":
		case "ws", "websocket":
			wc, err := wsClient(c, f.wsHost(), tr.Path)
			if err != nil {
				c.Close()
				return nil, err
			}
			return wc, nil
		case "http", "h2":
			return nil, fmt.Errorf("%w: 传输层 %s", ErrUnsupportedFeature, tr.Type)
		case "grpc", "gun":
			return nil, fmt.Errorf("%w: 传输层 %s", ErrUnsupportedFeature, tr.Type)
		default:
			return nil, fmt.Errorf("%w: 传输层 %s", ErrUnsupportedFeature, tr.Type)
		}
	}
	return c, nil
}

func (f *connFactory) tlsConfig() *tls.Config {
	cfg := &tls.Config{}
	sni := f.n.SNI
	if f.n.TLS != nil {
		if f.n.TLS.SNI != "" {
			sni = f.n.TLS.SNI
		}
		if len(f.n.TLS.ALPN) > 0 {
			cfg.NextProtos = f.n.TLS.ALPN
		}
		if f.n.TLS.Insecure {
			cfg.InsecureSkipVerify = true
		}
	}
	if f.n.Insecure {
		cfg.InsecureSkipVerify = true
	}
	if len(cfg.NextProtos) == 0 && len(f.n.ALPN) > 0 {
		cfg.NextProtos = f.n.ALPN
	}
	if sni == "" {
		sni = f.n.Server
	}
	cfg.ServerName = sni
	if cfg.ServerName == "" {
		cfg.InsecureSkipVerify = true
	}
	return cfg
}

func (f *connFactory) useTLS() bool {
	if f.n.TLS != nil && f.n.TLS.Enabled {
		return true
	}
	// trojan / hysteria2 天然带 TLS；vless/vmess 只有显式启用才加。
	switch f.n.Protocol {
	case model.ProtoTrojan, model.ProtoHy2:
		return true
	}
	return false
}

func (f *connFactory) applyTLS(ctx context.Context, c net.Conn, plain bool) (net.Conn, error) {
	if plain || !f.useTLS() {
		return c, nil
	}
	tc := tls.Client(c, f.tlsConfig())
	if err := tc.HandshakeContext(ctx); err != nil {
		return c, err
	}
	return tc, nil
}

func (f *connFactory) wsHost() string {
	if f.n.Transport != nil && f.n.Transport.Host != "" {
		return f.n.Transport.Host
	}
	if f.n.TLS != nil && f.n.TLS.SNI != "" {
		return f.n.TLS.SNI
	}
	return f.n.Server
}

// ErrUnsupportedFeature 用于节点字段合法、但本实现暂不支持的高级特性（如 grpc、reality）。
var ErrUnsupportedFeature = fmt.Errorf("outbound: 不支持的节点特性")

// ---- WebSocket 客户端实现移到 netx（探活与出站复用同一份） ----

func wsClient(c net.Conn, host, path string) (net.Conn, error) {
	return netx.WSClient(c, host, path)
}

func parsePort(s string) (int, error) {
	p, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("端口非法: %q", s)
	}
	if p < 1 || p > 65535 {
		return 0, fmt.Errorf("端口越界: %d", p)
	}
	return p, nil
}

package outbound

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
)

// trojan：TLS 内先发 hex(sha224(password)) + CRLF，再发 CMD + SOCKS5 地址 + CRLF，随后即明文载荷。
type trojan struct {
	f    *connFactory
	hash string
}

func NewTrojan(n *model.Node, dial *netx.Dialer) (Outbound, error) {
	pw := n.Password
	if pw == "" {
		pw = n.UUID
	}
	if pw == "" {
		return nil, fmt.Errorf("trojan 节点缺少密码")
	}
	if n.Transport != nil {
		switch strings.ToLower(n.Transport.Type) {
		case "", "tcp", "raw", "none", "ws", "websocket":
		default:
			return nil, fmt.Errorf("%w: trojan 传输层 %s", ErrUnsupportedFeature, n.Transport.Type)
		}
	}
	return &trojan{f: newConnFactory(n, dial), hash: trojanHash(pw)}, nil
}

func (t *trojan) SupportsUDP() bool { return false }
func (t *trojan) Close() error      { return nil }

func (t *trojan) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := t.f.Dial(ctx, false)
	if err != nil {
		return nil, err
	}
	req := make([]byte, 0, 128)
	req = append(req, t.hash...)
	req = append(req, '\r', '\n', 0x01)
	req = append(req, socksAddr(addr)...)
	req = append(req, '\r', '\n')
	if _, err := c.Write(req); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// trojanHash 是 trojan 的密码摘要：sha224 的十六进制小写串（56 字符）。
func trojanHash(pw string) string {
	sum := sha256.Sum224([]byte(pw))
	return hex.EncodeToString(sum[:])
}

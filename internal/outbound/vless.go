package outbound

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
)

// vless：无状态明文头，请求 = 版本(0) + UUID(16) + 附加长度(0) + 命令(1=TCP) + 端口 + 地址，
// 服务端回 版本 + 附加长度 + 附加内容，之后双向透传。
type vless struct {
	f    *connFactory
	uuid [16]byte
}

func NewVLESS(n *model.Node, dial *netx.Dialer) (Outbound, error) {
	uid, err := parseUUID(n.UUID)
	if err != nil {
		return nil, fmt.Errorf("vless 节点 UUID 无效: %w", err)
	}
	if n.Flow != "" && n.Flow != "none" {
		return nil, fmt.Errorf("%w: vless flow=%s（本期不支持 vision）", ErrUnsupportedFeature, n.Flow)
	}
	if n.Transport != nil {
		switch strings.ToLower(n.Transport.Type) {
		case "", "tcp", "raw", "none", "ws", "websocket":
		default:
			return nil, fmt.Errorf("%w: vless 传输层 %s", ErrUnsupportedFeature, n.Transport.Type)
		}
	}
	return &vless{f: newConnFactory(n, dial), uuid: uid}, nil
}

func (v *vless) SupportsUDP() bool { return false }
func (v *vless) Close() error      { return nil }

func (v *vless) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := v.f.Dial(ctx, false)
	if err != nil {
		return nil, err
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		c.Close()
		return nil, err
	}
	port, err := parsePort(portStr)
	if err != nil {
		c.Close()
		return nil, err
	}
	req := make([]byte, 0, 32+len(host))
	req = append(req, 0x00)
	req = append(req, v.uuid[:]...)
	req = append(req, 0x00) // 无附加信息
	req = append(req, 0x01) // TCP
	req = append(req, byte(port>>8), byte(port))
	req = append(req, addrBytes(host)...)
	if _, err := c.Write(req); err != nil {
		c.Close()
		return nil, err
	}
	// 响应头不在这里读：服务端可能要先等到目标数据才回，
	// 阻塞等会和服务端形成死锁，改为首次 Read 时再消费。
	return &vlessConn{Conn: c}, nil
}

// vlessConn 延迟读取 VLESS 响应头（版本 + 附加长度 + 附加）。
type vlessConn struct {
	net.Conn
	checked bool
}

func (c *vlessConn) Read(p []byte) (int, error) {
	if !c.checked {
		c.checked = true
		var head [2]byte
		if _, err := io.ReadFull(c.Conn, head[:]); err != nil {
			return 0, err
		}
		if head[0] != 0 {
			return 0, fmt.Errorf("vless 响应版本异常: %d", head[0])
		}
		if head[1] > 0 {
			if _, err := io.CopyN(io.Discard, c.Conn, int64(head[1])); err != nil {
				return 0, err
			}
		}
	}
	return c.Conn.Read(p)
}

// addrBytes 只生成地址部分（不含端口），vless 把端口写在地址前面。
func addrBytes(host string) []byte {
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			return append([]byte{0x01}, v4...)
		}
		return append([]byte{0x03}, ip.To16()...)
	}
	if len(host) > 255 {
		host = host[:255]
	}
	return append([]byte{0x02, byte(len(host))}, host...)
}

// parseUUID 支持带/不带连字符的标准 UUID。
func parseUUID(s string) ([16]byte, error) {
	var out [16]byte
	clean := strings.ReplaceAll(strings.TrimSpace(s), "-", "")
	if len(clean) != 32 {
		return out, fmt.Errorf("长度应为 32 位十六进制")
	}
	b, err := hex.DecodeString(clean)
	if err != nil {
		return out, err
	}
	copy(out[:], b)
	return out, nil
}

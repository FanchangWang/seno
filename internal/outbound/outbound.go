// Package outbound 定义统一出站接口，并实现各协议（ss / ssr / vmess / vless /
// trojan / hysteria / hysteria2 / snell / mieru）与 socks5、http 上游。
// 直连不在这里：直连走 netx.Dialer（带 SO_MARK 绕开 TUN），由 runtime 直接调用。
// 后续阶段往这里加 vmess、vless、trojan、hysteria2 等实现，不改接口。
package outbound

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
)

// Outbound 是需求 5.2 的统一出站接口。
type Outbound interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	SupportsUDP() bool
	Close() error
}

// ErrUnsupportedProtocol 表示协议在需求白名单内但本阶段还没实现，
// 与"协议不在白名单"要区分开，便于日志和 API 说明。
var ErrUnsupportedProtocol = errors.New("outbound: 协议尚未实现")

// Build 根据节点构造出站。dial 用于直连类出站（socks5/http 上游也要先直连到上游）。
func Build(n *model.Node, dial *netx.Dialer, log *slog.Logger) (Outbound, error) {
	switch n.Protocol {
	case model.ProtoSS:
		return NewShadowsocks(n, dial)
	case model.ProtoVMess:
		return NewVMess(n, dial)
	case model.ProtoVLESS:
		return NewVLESS(n, dial)
	case model.ProtoTrojan:
		return NewTrojan(n, dial)
	case model.ProtoHy:
		return NewHysteria(n, dial)
	case model.ProtoHy2:
		return NewHysteria2(n, dial)
	case model.ProtoMieru:
		return NewMieru(n, dial)
	case model.ProtoSnell:
		return NewSnell(n, dial)
	case model.ProtoSSR:
		return NewShadowsocksR(n, dial)
	case model.ProtoSOCKS5:
		return NewSOCKS5(n, dial), nil
	case model.ProtoHTTP:
		return NewHTTPUpstream(n, dial), nil
	}
	return nil, fmt.Errorf("%w: %s", ErrUnsupportedProtocol, n.Protocol)
}

// ---- SOCKS5 上游 ----

type socks5Upstream struct {
	n    *model.Node
	dial *netx.Dialer
}

func NewSOCKS5(n *model.Node, dial *netx.Dialer) Outbound { return &socks5Upstream{n: n, dial: dial} }

func (s *socks5Upstream) SupportsUDP() bool { return false }
func (s *socks5Upstream) Close() error      { return nil }

func (s *socks5Upstream) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := s.dial.DialContext(ctx, "tcp", net.JoinHostPort(s.n.Server, strconv.Itoa(s.n.Port)))
	if err != nil {
		return nil, err
	}
	if err := socks5Handshake(c, s.n.Username, s.n.Password, addr); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func socks5Handshake(c net.Conn, user, pass, target string) error {
	if _, err := c.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil {
		return err
	}
	if buf[0] != 0x05 || buf[1] != 0x00 {
		return fmt.Errorf("socks5 上游拒绝了无认证方式: %v", buf)
	}
	req, err := buildSocks5Request(target)
	if err != nil {
		return err
	}
	if _, err := c.Write(req); err != nil {
		return err
	}
	// 应答：VER REP RSV ATYP ADDR PORT
	head := make([]byte, 4)
	if _, err := io.ReadFull(c, head); err != nil {
		return err
	}
	if head[1] != 0x00 {
		return fmt.Errorf("socks5 上游 CONNECT 失败: rep=%d", head[1])
	}
	var skip int
	switch head[3] {
	case 0x01:
		skip = 4
	case 0x04:
		skip = 16
	case 0x03:
		l := make([]byte, 1)
		if _, err := io.ReadFull(c, l); err != nil {
			return err
		}
		skip = int(l[0])
	default:
		return fmt.Errorf("socks5 上游返回未知地址类型 %d", head[3])
	}
	_, err = io.CopyN(io.Discard, c, int64(skip+2))
	return err
}

// buildSocks5Request 生成 CONNECT 请求；域名不预解析，交给上游。
func buildSocks5Request(target string) ([]byte, error) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, err
	}
	req := []byte{0x05, 0x01, 0x00}
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			req = append(req, 0x01)
			req = append(req, v4...)
		} else {
			req = append(req, 0x04)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			return nil, fmt.Errorf("域名过长")
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	req = append(req, byte(port>>8), byte(port))
	return req, nil
}

// ---- HTTP 上游（CONNECT） ----

type httpUpstream struct {
	n    *model.Node
	dial *netx.Dialer
}

func NewHTTPUpstream(n *model.Node, dial *netx.Dialer) Outbound {
	return &httpUpstream{n: n, dial: dial}
}

func (h *httpUpstream) SupportsUDP() bool { return false }
func (h *httpUpstream) Close() error      { return nil }

func (h *httpUpstream) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := h.dial.DialContext(ctx, "tcp", net.JoinHostPort(h.n.Server, strconv.Itoa(h.n.Port)))
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", addr, addr)
	if h.n.Username != "" {
		token := base64.StdEncoding.EncodeToString([]byte(h.n.Username + ":" + h.n.Password))
		fmt.Fprintf(&b, "Proxy-Authorization: Basic %s\r\n", token)
	}
	b.WriteString("Proxy-Connection: Keep-Alive\r\n\r\n")
	if _, err := io.WriteString(c, b.String()); err != nil {
		c.Close()
		return nil, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		c.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		c.Close()
		return nil, fmt.Errorf("http 上游 CONNECT 失败: %s", resp.Status)
	}
	// ReadResponse 可能已缓冲了后续字节，用包装连接把它吐回去。
	return &bufferedConn{Conn: c, r: br}, nil
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// 编译期确认接口实现。
var (
	_ Outbound = (*socks5Upstream)(nil)
	_ Outbound = (*httpUpstream)(nil)
	_ Outbound = (*shadowsocks)(nil)
)

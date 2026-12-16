// Package inbound 实现需求 5.1 的 mixed 端口：
// 按首字节区分 SOCKS5（0x05）与 HTTP，共用一个端口。
package inbound

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DialFunc 由运行时注入：它负责"按策略挑一条路径并连出去"。
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

type Mixed struct {
	ln   net.Listener
	dial DialFunc
	log  *slog.Logger
	wg   sync.WaitGroup
}

func NewMixed(addr string, dial DialFunc, log *slog.Logger) (*Mixed, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("监听 %s 失败: %w", addr, err)
	}
	return &Mixed{ln: ln, dial: dial, log: log}, nil
}

func (m *Mixed) Addr() string { return m.ln.Addr().String() }

func (m *Mixed) Close() error { return m.ln.Close() }

// maxConns 是在途连接上限。1GB 设备上不能无上限地 accept：
// 浏览器开一堆标签页就是几百条 keep-alive，跑飞了会把 fd 和内存一起耗尽。
// 超限时直接关掉新连接——客户端会重连，比整机卡死好。
const maxConns = 1024

// Serve 接受连接直到 ctx 取消或监听被关闭。
func (m *Mixed) Serve(ctx context.Context) error {
	go func() {
		<-ctx.Done()
		m.ln.Close()
	}()
	sem := make(chan struct{}, maxConns)
	for {
		c, err := m.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				m.wg.Wait()
				return nil
			}
			// 单个 accept 失败不应拖垮整个端口；短暂退避避免 EMFILE 之类错误把 CPU 打满。
			m.log.Warn("accept 失败", "err", err)
			time.Sleep(10 * time.Millisecond)
			continue
		}
		select {
		case sem <- struct{}{}:
		default:
			m.log.Warn("连接数超过上限，拒绝新连接", "limit", maxConns, "remote", c.RemoteAddr().String())
			_ = c.Close()
			continue
		}
		m.wg.Add(1)
		go func() {
			defer func() { <-sem }()
			defer m.wg.Done()
			m.handle(ctx, c)
		}()
	}
}

func (m *Mixed) handle(ctx context.Context, c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
	first, err := br.Peek(1)
	if err != nil {
		return
	}
	// 首字节到了就进入协议握手：整体给 60 秒（SOCKS5 握手 + 请求头，或 HTTP 请求头）。
	// 没有这个上限时，连上不发数据的连接会一直占着一个 goroutine 和 fd。
	_ = c.SetDeadline(time.Now().Add(60 * time.Second))

	if first[0] == 0x05 {
		m.handleSOCKS5(ctx, c, br)
		return
	}
	m.handleHTTP(ctx, c, br)
}

// ---- SOCKS5 ----

func (m *Mixed) handleSOCKS5(ctx context.Context, c net.Conn, br *bufio.Reader) {
	// 握手：VER NMETHODS METHODS...
	head := make([]byte, 2)
	if _, err := io.ReadFull(br, head); err != nil {
		return
	}
	if head[0] != 0x05 {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(br, methods); err != nil {
		return
	}
	// 只支持无认证：0x00；客户端没有提供时回 0xFF 让它直接失败。
	hasNoAuth := false
	for _, m := range methods {
		if m == 0x00 {
			hasNoAuth = true
			break
		}
	}
	if !hasNoAuth {
		_, _ = c.Write([]byte{0x05, 0xFF})
		return
	}
	if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
		return
	}

	// 请求：VER CMD RSV ATYP ADDR PORT
	req := make([]byte, 4)
	if _, err := io.ReadFull(br, req); err != nil {
		return
	}
	if req[0] != 0x05 {
		return
	}
	if req[2] != 0x00 {
		writeSocksReply(c, 0x01) // general failure
		return
	}
	host, err := readSocksAddr(br, req[3])
	if err != nil {
		writeSocksReply(c, 0x08) // Address type not supported
		return
	}
	if req[1] != 0x01 { // 只支持 CONNECT
		// 5.1：UDP ASSOCIATE 立即回 0x07，让客户端马上回退 TCP。
		writeSocksReply(c, 0x07)
		m.log.Debug("拒绝非 CONNECT 命令", "cmd", req[1], "remote", c.RemoteAddr().String())
		return
	}

	target := host
	up, err := m.dial(ctx, "tcp", target)
	if err != nil {
		writeSocksReply(c, 0x05) // Connection refused
		m.log.Debug("出站失败", "target", target, "err", err)
		return
	}
	defer up.Close()
	if err := writeSocksReply(c, 0x00); err != nil {
		return
	}
	m.pipe(c, br, up)
}

func readSocksAddr(r io.Reader, atyp byte) (string, error) {
	var host string
	switch atyp {
	case 0x01:
		b := make([]byte, 4)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		host = net.IP(b).String()
	case 0x04:
		b := make([]byte, 16)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		host = net.IP(b).String()
	case 0x03:
		l := make([]byte, 1)
		if _, err := io.ReadFull(r, l); err != nil {
			return "", err
		}
		b := make([]byte, int(l[0]))
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		if len(b) == 0 {
			return "", fmt.Errorf("域名为空")
		}
		host = string(b)
	default:
		return "", fmt.Errorf("未知地址类型 %d", atyp)
	}
	p := make([]byte, 2)
	if _, err := io.ReadFull(r, p); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, strconv.Itoa(int(p[0])<<8|int(p[1]))), nil
}

func writeSocksReply(c net.Conn, rep byte) error {
	// VER REP RSV ATYP=IPv4 ADDR 0.0.0.0 PORT 0
	_, err := c.Write([]byte{0x05, rep, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
	return err
}

// ---- HTTP ----

func (m *Mixed) handleHTTP(ctx context.Context, c net.Conn, br *bufio.Reader) {
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	defer req.Body.Close()

	if req.Method == http.MethodConnect {
		target := withDefaultPort(req.Host, "443")
		up, err := m.dial(ctx, "tcp", target)
		if err != nil {
			io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
			m.log.Debug("CONNECT 出站失败", "target", target, "err", err)
			return
		}
		defer up.Close()
		if _, err := io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		// br 里可能已经缓存了客户端发来的首段 TLS 数据，必须一起转发。
		m.pipe(c, br, up)
		return
	}

	// 普通 HTTP 代理请求：转发一次后关闭（CONNECT 才是主要用法）。
	if req.URL == nil || req.URL.Host == "" {
		io.WriteString(c, "HTTP/1.1 400 Bad Request\r\n\r\n")
		return
	}
	up, err := m.dial(ctx, "tcp", withDefaultPort(req.URL.Host, "80"))
	if err != nil {
		m.log.Debug("HTTP 出站失败", "target", req.URL.Host, "err", err)
		io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer up.Close()
	// 这条路径不复用 pipe，自己撤掉前面对客户端的握手 deadline，
	// 否则 60 秒后的响应写入会直接超时失败。
	_ = c.SetDeadline(time.Time{})

	out := *req
	out.RequestURI = ""
	out.URL.Scheme = ""
	out.URL.Host = ""
	out.Header.Del("Proxy-Connection")
	out.Header.Del("Proxy-Authorization")
	if err := out.Write(up); err != nil {
		return
	}
	_ = up.SetDeadline(time.Now().Add(2 * time.Minute))
	// 只转发第一个请求，客户端后续字节丢弃；但它断开时要立刻关掉上游写侧，
	// 否则 keep-alive 的上游不会发数据，io.Copy 会一直挂到超时，连接记录也会残留。
	clientGone := make(chan struct{})
	go func() {
		defer close(clientGone)
		io.Copy(io.Discard, br)
		closeWrite(up)
	}()
	io.Copy(c, up)
	_ = c.Close()
	<-clientGone
}

// withDefaultPort 给缺少端口的 host 补默认端口。
// HTTP 代理请求行里的 Host 常常不带端口，直接拿去 dial 会失败。
func withDefaultPort(host, port string) string {
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	// 纯 IPv6 字面量（含冒号但没有方括号）也要补端口。
	return net.JoinHostPort(strings.Trim(host, "[]"), port)
}

// pipe 双向复制；src 侧先用 br 把已缓冲字节吐出去。
func (m *Mixed) pipe(client net.Conn, br *bufio.Reader, up net.Conn) {
	// 握手已完成：撤掉握手期的 deadline，长连接该挂多久挂多久。
	_ = client.SetDeadline(time.Time{})
	_ = up.SetDeadline(time.Time{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		n, err := io.Copy(up, br)
		m.log.Debug("pipe 上行结束", "bytes", n, "err", err)
		closeWrite(up)
	}()
	go func() {
		defer wg.Done()
		n, err := io.Copy(client, up)
		m.log.Debug("pipe 下行结束", "bytes", n, "err", err)
		closeWrite(client)
	}()
	wg.Wait()
}

func closeWrite(c net.Conn) {
	if tcp, ok := c.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
		return
	}
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

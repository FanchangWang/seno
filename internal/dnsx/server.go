package dnsx

// 最小 DNS 服务（需求 7.1）：TUN 内的 A 查询一律返回 fake-ip，不查上游；
// AAAA 在 enable_ipv6=false 时返回空应答。UDP 与 TCP 都支持（TCP 只是兜底）。

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"time"
)

const (
	TypeA    = 1
	TypeAAAA = 28
	ClassIN  = 1
)

// Server 是 fake-ip DNS 服务；HandleQuery 与监听解耦，TUN 劫持可以直接复用。
type Server struct {
	fake   *FakeIP
	ipv6   bool
	ttl    uint32
	log    *slog.Logger
	listen string

	// 非 A 查询（主要是 AAAA）在 enable_ipv6 时转发给上游。
	upstream []string
	timeout  time.Duration
	dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	// real=true 时 A 查询也走上游真实解析（没有 TUN 接住 fake-ip）。
	real bool
}

// NewServer 构造 DNS 服务；listen 为空表示不启动监听（只供 TUN 使用）。
func NewServer(fake *FakeIP, enableIPv6 bool, listen string, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{fake: fake, ipv6: enableIPv6, ttl: 1, log: log, listen: listen}
}

// SetUpstream 配置上游 DNS 与超时，供 AAAA 等真实解析使用（需求 7.3）。
// 必须在 Serve/HandleQuery 之前调用。
func (s *Server) SetUpstream(servers []string, timeout time.Duration) {
	s.upstream = append([]string(nil), servers...)
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	s.timeout = timeout
}

// SetDial 注入上游查询的拨号器；TUN 模式下必须带直连 mark，否则查询会被自己吞掉。
func (s *Server) SetDial(fn func(ctx context.Context, network, addr string) (net.Conn, error)) {
	s.dial = fn
}

// SetRealMode 决定 A 查询返回什么。
//
// fake-ip 只有 TUN 能把它接住：TUN 关掉时（Windows、或显式 tun.enabled=false），
// 返回 198.18.x 等于把域名解析成不可达地址，任何把系统 DNS 指向本机的程序都会
// 立刻断网。所以没有 TUN 时必须返回上游的真实解析结果。
func (s *Server) SetRealMode(real bool) { s.real = real }

// FakeIP 暴露映射表，供运行时反查。
func (s *Server) FakeIP() *FakeIP { return s.fake }

// Serve 同时监听 UDP 与 TCP，直到 ctx 取消。
func (s *Server) Serve(ctx context.Context) error {
	addr := s.listen
	if addr == "" {
		<-ctx.Done()
		return nil
	}
	pc, ln, err := listenDNS(addr)
	if err != nil {
		// 通配地址被系统解析器（systemd-resolved 之类）占住时，改绑具体地址：
		// 53 端口按地址区分，127.0.0.53 被占不影响 eth0:53 与 127.0.0.1:53。
		alts := fallbackAddrs(addr)
		firstErr := err
		bound := ""
		for _, alt := range alts {
			if pc2, ln2, err2 := listenDNS(alt); err2 == nil {
				pc, ln, err, bound = pc2, ln2, nil, alt
				break
			}
		}
		if bound == "" {
			return firstErr
		}
		s.log.Warn("DNS 监听地址被占用，改为绑定具体地址",
			"want", addr, "addr", bound, "err", firstErr)
		addr = bound
	}
	s.log.Info("DNS 服务已监听", "addr", addr, "enable_ipv6", s.ipv6)
	go s.serveUDP(ctx, pc)
	go s.serveTCP(ctx, ln)
	<-ctx.Done()
	pc.Close()
	ln.Close()
	return nil
}

// listenDNS 同时占用 UDP 与 TCP，任一失败就把已绑定的另一半关掉。
func listenDNS(addr string) (net.PacketConn, net.Listener, error) {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return nil, nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		pc.Close()
		return nil, nil, err
	}
	return pc, ln, nil
}

// fallbackAddrs 给出通配地址绑不上时的候选：先本机局域网 IPv4（局域网仍能用），
// 再 loopback。已经是具体地址时返回空，调用方直接把错误抛出去。
func fallbackAddrs(addr string) []string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil
	}
	if host != "" && host != "0.0.0.0" && host != "::" {
		return nil
	}
	out := make([]string, 0, 4)
	for _, ip := range localIPv4() {
		out = append(out, net.JoinHostPort(ip, port))
	}
	return append(out, net.JoinHostPort("127.0.0.1", port))
}

// localIPv4 列出可用的本机 IPv4，跳过回环与容器/网桥/隧道这类虚拟网卡。
func localIPv4() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isVirtualIface(ifc.Name) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if v4 := ipn.IP.To4(); v4 != nil {
				out = append(out, v4.String())
			}
		}
	}
	return out
}

func isVirtualIface(name string) bool {
	for _, p := range []string{"veth", "docker", "br-", "virbr", "cni", "flannel", "dummy", "tailscale", "zt", "seno"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func (s *Server) serveUDP(ctx context.Context, pc net.PacketConn) {
	buf := make([]byte, 1500)
	// 上游 AAAA 查询可能耗时，单个请求放到独立 goroutine，避免阻塞其它查询。
	sem := make(chan struct{}, 64)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		req := make([]byte, n)
		copy(req, buf[:n])
		sem <- struct{}{}
		go func(req []byte, from net.Addr) {
			defer func() { <-sem }()
			resp, ok := s.HandleQuery(req)
			if !ok {
				return
			}
			_, _ = pc.WriteTo(resp, from)
		}(req, from)
	}
}

func (s *Server) serveTCP(ctx context.Context, ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go s.handleTCPConn(ctx, c)
	}
}

func (s *Server) handleTCPConn(ctx context.Context, c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(c, hdr[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(hdr[:]))
		if n <= 0 || n > 4096 {
			return
		}
		msg := make([]byte, n)
		if _, err := io.ReadFull(c, msg); err != nil {
			return
		}
		resp, ok := s.HandleQuery(msg)
		if !ok {
			return
		}
		out := make([]byte, 2+len(resp))
		binary.BigEndian.PutUint16(out, uint16(len(resp)))
		copy(out[2:], resp)
		if _, err := c.Write(out); err != nil {
			return
		}
	}
}

// HandleQuery 处理一条 DNS 报文，返回响应；ok=false 表示报文无法解析。
func (s *Server) HandleQuery(req []byte) ([]byte, bool) {
	id, name, qtype, qclass, qEnd, err := parseQuestion(req)
	if err != nil {
		return nil, false
	}
	name = strings.TrimSuffix(strings.ToLower(name), ".")

	resp := make([]byte, 12, 12+qEnd-12+16)
	binary.BigEndian.PutUint16(resp[0:], id)
	// QR=1, RD 沿用请求, RA=1
	flags := uint16(0x8000 | 0x0080)
	if len(req) >= 4 && req[2]&0x01 != 0 {
		flags |= 0x0100
	}
	binary.BigEndian.PutUint16(resp[2:], flags)
	binary.BigEndian.PutUint16(resp[4:], 1) // QDCOUNT
	resp = append(resp, req[12:qEnd]...)

	if qclass != ClassIN {
		binary.BigEndian.PutUint16(resp[6:], 0)
		return resp, true
	}

	switch qtype {
	case TypeA:
		// 无 TUN 时直接给真实地址；有 TUN 时给 fake-ip，由 TUN 按域名还原目标。
		if s.real {
			if len(s.upstream) > 0 {
				if out, ok := s.forward(req); ok {
					return out, true
				}
			}
			binary.BigEndian.PutUint16(resp[6:], 0)
			break
		}
		ip := s.fake.Allocate(name)
		if !ip.IsValid() {
			break
		}
		binary.BigEndian.PutUint16(resp[6:], 1) // ANCOUNT
		resp = appendAnswer(resp, ip, s.ttl)
	default:
		// AAAA 等类型：enable_ipv6 且有上游时真实解析，否则返回空应答。
		if s.ipv6 && len(s.upstream) > 0 {
			if out, ok := s.forward(req); ok {
				return out, true
			}
		}
		binary.BigEndian.PutUint16(resp[6:], 0)
	}
	return resp, true
}

// forward 把报文转给上游并返回原始响应（ID 由上游原样带回）。
func (s *Server) forward(req []byte) ([]byte, bool) {
	timeout := s.timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var lastErr error
	for _, srv := range s.upstream {
		addr := srv
		if _, _, err := net.SplitHostPort(addr); err != nil {
			addr = net.JoinHostPort(srv, "53")
		}
		var (
			c   net.Conn
			err error
		)
		if s.dial != nil {
			c, err = s.dial(ctx, "udp", addr)
		} else {
			var d net.Dialer
			c, err = d.DialContext(ctx, "udp", addr)
		}
		if err != nil {
			lastErr = err
			continue
		}
		_ = c.SetDeadline(time.Now().Add(timeout))
		if _, err = c.Write(req); err != nil {
			c.Close()
			lastErr = err
			continue
		}
		buf := make([]byte, 4096)
		n, err := c.Read(buf)
		c.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if n < 12 || binary.BigEndian.Uint16(buf[0:]) != binary.BigEndian.Uint16(req[0:]) {
			lastErr = errors.New("上游响应非法或 ID 不匹配")
			continue
		}
		out := make([]byte, n)
		copy(out, buf[:n])
		return out, true
	}
	if lastErr != nil {
		s.log.Debug("DNS 上游查询失败", "err", lastErr)
	}
	return nil, false
}

// appendAnswer 追加一条 A 记录，名字用压缩指针指向问题段的域名（0xC00C）。
func appendAnswer(buf []byte, ip netip.Addr, ttl uint32) []byte {
	buf = append(buf, 0xC0, 0x0C)
	buf = binary.BigEndian.AppendUint16(buf, TypeA)
	buf = binary.BigEndian.AppendUint16(buf, ClassIN)
	buf = binary.BigEndian.AppendUint32(buf, ttl)
	buf = binary.BigEndian.AppendUint16(buf, 4)
	b := ip.As4()
	buf = append(buf, b[:]...)
	return buf
}

// parseQuestion 解析首条问题，返回 id、域名、类型、类，以及问题段结束位置。
func parseQuestion(msg []byte) (id uint16, name string, qtype, qclass uint16, end int, err error) {
	if len(msg) < 12 {
		return 0, "", 0, 0, 0, errors.New("DNS 报文过短")
	}
	id = binary.BigEndian.Uint16(msg[0:])
	qd := int(binary.BigEndian.Uint16(msg[4:]))
	if qd != 1 {
		return 0, "", 0, 0, 0, errors.New("只支持单问题查询")
	}
	i := 12
	var sb strings.Builder
	for {
		if i >= len(msg) {
			return 0, "", 0, 0, 0, errors.New("域名截断")
		}
		l := int(msg[i])
		i++
		if l == 0 {
			break
		}
		if l&0xC0 != 0 {
			return 0, "", 0, 0, 0, errors.New("问题段不支持压缩指针")
		}
		if i+l > len(msg) {
			return 0, "", 0, 0, 0, errors.New("标签截断")
		}
		if sb.Len() > 0 {
			sb.WriteByte('.')
		}
		sb.Write(msg[i : i+l])
		i += l
	}
	if i+4 > len(msg) {
		return 0, "", 0, 0, 0, errors.New("问题段截断")
	}
	qtype = binary.BigEndian.Uint16(msg[i:])
	qclass = binary.BigEndian.Uint16(msg[i+2:])
	return id, sb.String(), qtype, qclass, i + 4, nil
}

package outbound

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	"golang.org/x/crypto/chacha20poly1305"
)

// shadowsocks 实现 AEAD（SIP004）TCP 客户端。
// 2022 系（blake3 派生）不在本阶段范围，遇到时返回明确错误而不是静默失败。
type shadowsocks struct {
	n    *model.Node
	dial *netx.Dialer
}

func NewShadowsocks(n *model.Node, dial *netx.Dialer) (Outbound, error) {
	if strings.HasPrefix(n.Method, "2022-") {
		return nil, fmt.Errorf("shadowsocks 2022 方法 %q 尚未实现", n.Method)
	}
	if _, err := newAEAD(n.Method, evpBytesToKey(n.Password, keySizeOf(n.Method))); err != nil {
		return nil, err
	}
	return &shadowsocks{n: n, dial: dial}, nil
}

func (s *shadowsocks) SupportsUDP() bool { return false }
func (s *shadowsocks) Close() error      { return nil }

func (s *shadowsocks) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	raw, err := s.dial.DialContext(ctx, "tcp", net.JoinHostPort(s.n.Server, strconv.Itoa(s.n.Port)))
	if err != nil {
		return nil, err
	}
	c := raw
	// 插件传输（目前支持 v2ray-plugin 的 websocket 模式）套在 ss 流下面。
	// 插件不支持的必须在发送任何数据前失败，避免把明文流量当加密流量发出去。
	if s.n.Plugin != nil {
		wrapped, perr := openPluginStream(ctx, raw, s.n, s.n.Plugin)
		if perr != nil {
			raw.Close()
			return nil, perr
		}
		c = wrapped
	}
	key := evpBytesToKey(s.n.Password, keySizeOf(s.n.Method))
	sc, err := newSSConn(c, key, s.n.Method, addr)
	if err != nil {
		c.Close()
		return nil, err
	}
	return sc, nil
}

// openPluginStream 按 shadowsocks 插件参数套一层传输。
// v2ray-plugin 的 websocket 模式就是 "TLS（可选）+ WebSocket"，载荷仍是原始 ss 流。
func openPluginStream(ctx context.Context, raw net.Conn, n *model.Node, p *model.Plugin) (net.Conn, error) {
	switch p.Name {
	case "v2ray-plugin":
	default:
		return nil, fmt.Errorf("shadowsocks 插件 %q 尚未实现", p.Name)
	}
	if p.Mode != "" && p.Mode != "websocket" {
		return nil, fmt.Errorf("v2ray-plugin 模式 %q 尚未实现（只支持 websocket）", p.Mode)
	}

	var c net.Conn = raw
	if p.TLS {
		sni := p.Host
		if sni == "" {
			sni = n.Server
		}
		if h, _, err := net.SplitHostPort(sni); err == nil {
			sni = h
		}
		insecure := n.TLS != nil && n.TLS.Insecure
		tc := tls.Client(raw, &tls.Config{ServerName: sni, InsecureSkipVerify: insecure})
		if err := tc.HandshakeContext(ctx); err != nil {
			return nil, fmt.Errorf("插件 TLS 握手失败: %w", err)
		}
		c = tc
	}
	host := p.Host
	if host == "" {
		host = n.Server
	}
	return wsClient(c, host, p.Path)
}

func keySizeOf(method string) int {
	switch method {
	case "aes-128-gcm":
		return 16
	case "aes-192-gcm":
		return 24
	case "aes-256-gcm", "chacha20-ietf-poly1305", "chacha20-poly1305", "xchacha20-ietf-poly1305":
		return 32
	}
	return 32
}

func newAEAD(method string, key []byte) (cipher.AEAD, error) {
	switch method {
	case "aes-128-gcm", "aes-192-gcm", "aes-256-gcm":
		blk, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		return cipher.NewGCM(blk)
	case "chacha20-ietf-poly1305", "chacha20-poly1305":
		return chacha20poly1305.New(key)
	case "xchacha20-ietf-poly1305":
		return chacha20poly1305.NewX(key)
	}
	return nil, fmt.Errorf("不支持的加密方法 %q", method)
}

// evpBytesToKey 是 shadowsocks 的传统密钥派生。
// 注意这里是 OpenSSL EVP_BytesToKey 的 MD5 版本（与 Python/C 实现一致），
// 不是 SHA1——写成 SHA1 时握手会直接 AEAD 认证失败。
func evpBytesToKey(password string, keyLen int) []byte {
	var out, prev []byte
	for len(out) < keyLen {
		h := md5.New()
		h.Write(prev)
		h.Write([]byte(password))
		prev = h.Sum(nil)
		out = append(out, prev...)
	}
	return out[:keyLen]
}

// hkdfSHA1 取 salt 与主密钥派生会话子密钥（SIP004 只要求 32 字节输出）。
func hkdfSHA1(key, salt []byte, outLen int) []byte {
	// HKDF-Extract
	ext := hmac.New(sha1.New, salt)
	ext.Write(key)
	prk := ext.Sum(nil)
	// HKDF-Expand，info 固定为 "ss-subkey"
	const info = "ss-subkey"
	var out, t []byte
	for i := byte(1); len(out) < outLen; i++ {
		h := hmac.New(sha1.New, prk)
		h.Write(t)
		h.Write([]byte(info))
		h.Write([]byte{i})
		t = h.Sum(nil)
		out = append(out, t...)
	}
	return out[:outLen]
}

const maxChunk = 0x3FFF

// ssConn 是 shadowsocks 的流式连接：读写各自维护 nonce 与子密钥。
type ssConn struct {
	net.Conn
	method string
	key    []byte

	rAEAD  cipher.AEAD
	rNonce []byte
	rBuf   []byte
	rInit  bool

	wAEAD  cipher.AEAD
	wNonce []byte
	wInit  bool
}

func newSSConn(c net.Conn, key []byte, method, target string) (*ssConn, error) {
	sc := &ssConn{Conn: c, method: method, key: key}
	// 客户端先写 salt，再写地址头 + 首段数据。
	salt := make([]byte, len(key))
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	if _, err := c.Write(salt); err != nil {
		return nil, err
	}
	aead, err := newAEAD(method, hkdfSHA1(key, salt, len(key)))
	if err != nil {
		return nil, err
	}
	sc.wAEAD = aead
	sc.wNonce = make([]byte, aead.NonceSize())
	sc.wInit = true

	if _, err := sc.writeChunk(socksAddr(target)); err != nil {
		return nil, err
	}
	return sc, nil
}

func (c *ssConn) Read(p []byte) (int, error) {
	if len(c.rBuf) > 0 {
		n := copy(p, c.rBuf)
		c.rBuf = c.rBuf[n:]
		return n, nil
	}
	if !c.rInit {
		salt := make([]byte, len(c.key))
		if _, err := io.ReadFull(c.Conn, salt); err != nil {
			return 0, err
		}
		aead, err := newAEAD(c.method, hkdfSHA1(c.key, salt, len(c.key)))
		if err != nil {
			return 0, err
		}
		c.rAEAD = aead
		c.rNonce = make([]byte, aead.NonceSize())
		c.rInit = true
	}
	// 长度块：2 字节明文 + tag
	lenCt := make([]byte, 2+c.rAEAD.Overhead())
	if _, err := io.ReadFull(c.Conn, lenCt); err != nil {
		return 0, err
	}
	lenPt, err := c.rAEAD.Open(nil, c.rNonce, lenCt, nil)
	if err != nil {
		return 0, fmt.Errorf("shadowsocks 长度解密失败: %w", err)
	}
	increment(c.rNonce)
	n := int(binary.BigEndian.Uint16(lenPt))

	payload := make([]byte, n+c.rAEAD.Overhead())
	if _, err := io.ReadFull(c.Conn, payload); err != nil {
		return 0, err
	}
	pt, err := c.rAEAD.Open(nil, c.rNonce, payload, nil)
	if err != nil {
		return 0, fmt.Errorf("shadowsocks 载荷解密失败: %w", err)
	}
	increment(c.rNonce)
	c.rBuf = pt
	m := copy(p, c.rBuf)
	c.rBuf = c.rBuf[m:]
	return m, nil
}

func (c *ssConn) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n := len(p)
		if n > maxChunk {
			n = maxChunk
		}
		if _, err := c.writeChunk(p[:n]); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

func (c *ssConn) writeChunk(p []byte) (int, error) {
	var lb [2]byte
	binary.BigEndian.PutUint16(lb[:], uint16(len(p)))
	lenCt := c.wAEAD.Seal(nil, c.wNonce, lb[:], nil)
	increment(c.wNonce)
	payloadCt := c.wAEAD.Seal(nil, c.wNonce, p, nil)
	increment(c.wNonce)
	buf := make([]byte, 0, len(lenCt)+len(payloadCt))
	buf = append(buf, lenCt...)
	buf = append(buf, payloadCt...)
	if _, err := c.Conn.Write(buf); err != nil {
		return 0, err
	}
	return len(p), nil
}

func increment(nonce []byte) {
	for i := range nonce {
		nonce[i]++
		if nonce[i] != 0 {
			return
		}
	}
}

// socksAddr 把 host:port 编成 SOCKS5 地址格式，shadowsocks 的地址头与它一致。
func socksAddr(target string) []byte {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		// 极端情况下按域名处理，交给对端报错。
		return append([]byte{0x03, byte(len(target))}, target...)
	}
	port, _ := strconv.Atoi(portStr)
	var out []byte
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			out = append([]byte{0x01}, v4...)
		} else {
			out = append(out, 0x04)
			out = append(out, ip.To16()...)
		}
	} else {
		out = append(out, 0x03, byte(len(host)))
		out = append(out, host...)
	}
	return append(out, byte(port>>8), byte(port))
}

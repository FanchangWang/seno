package outbound

// v2ray-plugin（shadowsocks over websocket）的端到端测试：
// 本地起一个"WS 握手 + SS 分块"的假服务端，验证插件层只是把 ss 流装进 ws 帧。

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
)

// wsServerSide 是服务端视角的 ws 连接：读客户端帧（带掩码）、写不掩码帧。
type wsServerSide struct {
	net.Conn
	br  *bufio.Reader
	buf []byte
}

func (s *wsServerSide) Read(p []byte) (int, error) {
	if len(s.buf) > 0 {
		n := copy(p, s.buf)
		s.buf = s.buf[n:]
		return n, nil
	}
	for {
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(s.br, hdr); err != nil {
			return 0, err
		}
		op := hdr[0] & 0x0f
		masked := hdr[1]&0x80 != 0
		n := int(hdr[1] & 0x7f)
		switch n {
		case 126:
			ext := make([]byte, 2)
			if _, err := io.ReadFull(s.br, ext); err != nil {
				return 0, err
			}
			n = int(ext[0])<<8 | int(ext[1])
		case 127:
			ext := make([]byte, 8)
			if _, err := io.ReadFull(s.br, ext); err != nil {
				return 0, err
			}
			n = 0
			for _, b := range ext {
				n = n<<8 | int(b)
			}
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(s.br, mask[:]); err != nil {
				return 0, err
			}
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(s.br, data); err != nil {
			return 0, err
		}
		if masked {
			for i := range data {
				data[i] ^= mask[i%4]
			}
		}
		if op == 0x8 {
			return 0, io.EOF
		}
		if op == 0x9 || len(data) == 0 {
			continue
		}
		s.buf = data
		n = copy(p, s.buf)
		s.buf = s.buf[n:]
		return n, nil
	}
}

func (s *wsServerSide) Write(p []byte) (int, error) {
	frame := []byte{0x82}
	switch n := len(p); {
	case n < 126:
		frame = append(frame, byte(n))
	case n <= 65535:
		frame = append(frame, 126, byte(n>>8), byte(n))
	default:
		frame = append(frame, 127, 0, 0, 0, 0, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	frame = append(frame, p...)
	if _, err := s.Conn.Write(frame); err != nil {
		return 0, err
	}
	return len(p), nil
}

// fakeSSWSServer 起一个 SS + v2ray-plugin(ws) 的假服务端，返回监听地址。
func fakeSSWSServer(t *testing.T, method, password string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		// 先完成 WS 握手：读请求头、校验 Upgrade、回 101。
		br := bufio.NewReader(c)
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		if req.Header.Get("Upgrade") != "websocket" {
			return
		}
		if _, err := io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\n"+
			"Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n\r\n"); err != nil {
			return
		}
		serveFakeSS(&wsServerSide{Conn: c, br: br}, method, password)
	}()
	return ln.Addr().String()
}

// serveFakeSS 在已建立的连接上扮演 SS 服务端：读客户端 salt 与首块，回自己的 salt + "pong"。
func serveFakeSS(c net.Conn, method, password string) {
	key := evpBytesToKey(password, keySizeOf(method))
	salt := make([]byte, len(key))
	if _, err := io.ReadFull(c, salt); err != nil {
		return
	}
	aead, err := newAEAD(method, hkdfSHA1(key, salt, len(key)))
	if err != nil {
		return
	}
	if _, err := readChunk(c, aead, make([]byte, aead.NonceSize())); err != nil {
		return
	}
	salt2 := make([]byte, len(key))
	for i := range salt2 {
		salt2[i] = byte(i + 7)
	}
	if _, err := c.Write(salt2); err != nil {
		return
	}
	aead2, err := newAEAD(method, hkdfSHA1(key, salt2, len(key)))
	if err != nil {
		return
	}
	_ = writeChunk(c, aead2, make([]byte, aead2.NonceSize()), []byte("pong"))
}

func TestShadowsocksV2rayPluginWebsocket(t *testing.T) {
	addr := fakeSSWSServer(t, "chacha20-ietf-poly1305", "secret")
	host, port := mustHostPort(t, addr)
	n := &model.Node{
		Protocol: model.ProtoSS, Server: host, Port: port,
		Method: "chacha20-ietf-poly1305", Password: "secret", Source: "test",
		Plugin: &model.Plugin{Name: "v2ray-plugin", Mode: "websocket", Path: "/ws", Host: "cdn.example.com"},
	}
	o, err := NewShadowsocks(n, netx.NewDialer(netx.NewBypass(config.TUN{}), 3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := o.DialContext(ctx, "tcp", "example.com:80")
	if err != nil {
		t.Fatalf("拨号失败: %v", err)
	}
	defer c.Close()
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if string(buf) != "pong" {
		t.Fatalf("得到 %q", buf)
	}
}

func TestShadowsocksPluginUnsupported(t *testing.T) {
	n := &model.Node{
		Protocol: model.ProtoSS, Server: "127.0.0.1", Port: 1,
		Method: "aes-128-gcm", Password: "x",
		Plugin: &model.Plugin{Name: "kcptun"},
	}
	if _, err := NewShadowsocks(n, netx.NewDialer(netx.NewBypass(config.TUN{}), time.Second)); err != nil {
		t.Fatalf("构造不应因插件失败: %v", err)
	}
	// 连接不上时先报拨号错误，与插件判断无关；这里只验证 openPluginStream 的拒绝路径。
	raw, cli := net.Pipe()
	defer raw.Close()
	defer cli.Close()
	if _, err := openPluginStream(context.Background(), raw, n, n.Plugin); err == nil {
		t.Fatal("kcptun 应返回未实现错误")
	}
}

func mustHostPort(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	var port int
	for _, ch := range portStr {
		port = port*10 + int(ch-'0')
	}
	return host, port
}

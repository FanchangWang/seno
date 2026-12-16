package outbound

import (
	"context"
	"crypto/cipher"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
)

// fakeSSServer 用与客户端相同的编码规则实现一个最小 SS 服务端，
// 用来验证 AEAD 分块、nonce 递增与地址头是否符合协议。
func fakeSSServer(t *testing.T, method, password string) (string, *net.TCPAddr) {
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
		key := evpBytesToKey(password, keySizeOf(method))
		// 读客户端 salt
		salt := make([]byte, len(key))
		if _, err := io.ReadFull(c, salt); err != nil {
			return
		}
		aead, err := newAEAD(method, hkdfSHA1(key, salt, len(key)))
		if err != nil {
			return
		}
		nonce := make([]byte, aead.NonceSize())
		addr, err := readChunk(c, aead, nonce)
		if err != nil {
			return
		}
		if len(addr) < 3 {
			return
		}
		// 回写：自己的 salt，再回一段数据
		salt2 := make([]byte, len(key))
		for i := range salt2 {
			salt2[i] = byte(i + 7)
		}
		c.Write(salt2)
		aead2, err := newAEAD(method, hkdfSHA1(key, salt2, len(key)))
		if err != nil {
			return
		}
		nonce2 := make([]byte, aead2.NonceSize())
		writeChunk(c, aead2, nonce2, []byte("pong"))
	}()
	return ln.Addr().String(), nil
}

func readChunk(r io.Reader, aead cipher.AEAD, nonce []byte) ([]byte, error) {
	lenCt := make([]byte, 2+aead.Overhead())
	if _, err := io.ReadFull(r, lenCt); err != nil {
		return nil, err
	}
	pt, err := aead.Open(nil, nonce, lenCt, nil)
	if err != nil {
		return nil, err
	}
	increment(nonce)
	n := int(binary.BigEndian.Uint16(pt))
	buf := make([]byte, n+aead.Overhead())
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	out, err := aead.Open(nil, nonce, buf, nil)
	if err != nil {
		return nil, err
	}
	increment(nonce)
	return out, nil
}

func writeChunk(w io.Writer, aead cipher.AEAD, nonce []byte, p []byte) error {
	var lb [2]byte
	binary.BigEndian.PutUint16(lb[:], uint16(len(p)))
	lenCt := aead.Seal(nil, nonce, lb[:], nil)
	increment(nonce)
	payCt := aead.Seal(nil, nonce, p, nil)
	increment(nonce)
	if _, err := w.Write(append(lenCt, payCt...)); err != nil {
		return err
	}
	return nil
}

func TestShadowsocksRoundTrip(t *testing.T) {
	for _, method := range []string{"aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305"} {
		addr, _ := fakeSSServer(t, method, "secret")
		host, portStr, _ := net.SplitHostPort(addr)
		port := 0
		for _, ch := range portStr {
			port = port*10 + int(ch-'0')
		}
		n := &model.Node{
			Protocol: model.ProtoSS, Server: host, Port: port,
			Method: method, Password: "secret", Source: "test",
		}
		o, err := NewShadowsocks(n, netx.NewDialer(netx.NewBypass(config.TUN{}), 3*time.Second))
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		c, err := o.DialContext(ctx, "tcp", "example.com:80")
		if err != nil {
			cancel()
			t.Fatalf("%s: 拨号失败 %v", method, err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(c, buf); err != nil {
			cancel()
			t.Fatalf("%s: 读取失败 %v", method, err)
		}
		if string(buf) != "pong" {
			t.Fatalf("%s: 得到 %q", method, buf)
		}
		c.Close()
		cancel()
	}
}

func TestShadowsocks2022Rejected(t *testing.T) {
	n := &model.Node{Protocol: model.ProtoSS, Method: "2022-blake3-aes-128-gcm", Password: "x"}
	if _, err := NewShadowsocks(n, netx.NewDialer(nil, time.Second)); err == nil {
		t.Fatal("2022 方法应返回未实现错误")
	}
}

func TestSocksAddrEncoding(t *testing.T) {
	if got := socksAddr("1.2.3.4:80"); got[0] != 0x01 || len(got) != 7 {
		t.Fatalf("IPv4 编码错误: %v", got)
	}
	if got := socksAddr("[2001:db8::1]:443"); got[0] != 0x04 || len(got) != 19 {
		t.Fatalf("IPv6 编码错误: %v", got)
	}
	if got := socksAddr("example.com:443"); got[0] != 0x03 || got[1] != 11 {
		t.Fatalf("域名编码错误: %v", got)
	}
}

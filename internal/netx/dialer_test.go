package netx

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/config"
)

func TestDialThroughBypass(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("无法监听本地端口:", err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		io.WriteString(c, "ok")
		c.Close()
	}()

	b := NewBypass(config.TUN{})
	if err := b.Setup(nil); err != nil {
		t.Fatalf("Setup 失败: %v", err)
	}
	defer b.Teardown()

	d := NewDialer(b, 3*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := d.DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "ok" {
		t.Fatalf("读到 %q", buf)
	}
}

func TestBypassNameOnNonTunHost(t *testing.T) {
	b := NewBypass(config.TUN{})
	if b.Name() == "" {
		t.Fatal("Bypass.Name 不能为空，启动日志依赖它确认实现")
	}
}

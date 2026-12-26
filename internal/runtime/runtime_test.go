package runtime

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/probe"
	"github.com/FanchangWang/seno/internal/rule"
	"github.com/FanchangWang/seno/internal/store"
)

// miniSocks5 是最简 SOCKS5 服务端（无认证、只支持 CONNECT），仅测试用。
// 返回监听地址与关闭函数，便于模拟"探测通过后进程挂掉"。
func miniSocks5(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				head := make([]byte, 2)
				if _, err := io.ReadFull(br, head); err != nil {
					return
				}
				io.ReadFull(br, make([]byte, int(head[1])))
				c.Write([]byte{0x05, 0x00})

				req := make([]byte, 4)
				if _, err := io.ReadFull(br, req); err != nil {
					return
				}
				var host string
				switch req[3] {
				case 0x01:
					b := make([]byte, 4)
					io.ReadFull(br, b)
					host = net.IP(b).String()
				case 0x03:
					l := make([]byte, 1)
					io.ReadFull(br, l)
					b := make([]byte, int(l[0]))
					io.ReadFull(br, b)
					host = string(b)
				default:
					return
				}
				p := make([]byte, 2)
				io.ReadFull(br, p)
				target := net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(p))))
				up, err := net.Dial("tcp", target)
				if err != nil {
					c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				c.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
				go io.Copy(up, br)
				io.Copy(c, up)
			}()
		}
	}()
	return ln.Addr().String(), func() { ln.Close() }
}

func echo(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	return ln.Addr().String()
}

func buildServer(t *testing.T, nodes []model.Node, targetURL string) *Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p, err := pool.Open(filepath.Join(t.TempDir(), "nodes"), st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Apply(context.Background(), nodes, "manual", "keep", nil); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Listen.Mixed = "127.0.0.1:0"
	cfg.Runtime.DialRetry = 2
	dialer := netx.NewDialer(netx.NewBypass(config.TUN{}), 3*time.Second)

	// 临时规则：一条 final: any，测试里不关心域名分流，只关心选路。
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "rules.yaml"),
		"version: 1\nrules:\n  - { name: final, match: { type: final }, action: any }\n")
	writeFile(t, filepath.Join(dir, "targets.yaml"),
		fmt.Sprintf("version: 1\ntargets:\n  - name: default\n    builtin: true\n    url: %q\n    expect_status: 2xx\n", targetURL))
	writeFile(t, filepath.Join(dir, "rulesets.yaml"), "version: 1\n")
	engine, err := rule.New(rule.Options{
		RulesPath:    filepath.Join(dir, "rules.yaml"),
		TargetsPath:  filepath.Join(dir, "targets.yaml"),
		RuleSetsPath: filepath.Join(dir, "rulesets.yaml"),
		DataDir:      dir,
		Log:          slog.Default(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)

	sched := probe.NewScheduler(dialer, p, st, cfg.Probe,
		func() map[string]*rule.Target { return engine.Targets() }, slog.Default())
	sched.RunOnce(context.Background(), rule.DefaultTarget)

	s, err := New(cfg, p, dialer, slog.Default(), engine, sched)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go s.Serve(ctx)
	t.Cleanup(func() { cancel(); s.Close() })
	return s
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// probeTarget 是探测用的 204 服务，代表"节点能正常出网"。
func probeTarget(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func socks5Node(addr string) model.Node {
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)
	n := model.Node{
		Protocol: model.ProtoSOCKS5, Server: host, Port: port, Source: "manual",
	}
	n.Normalize()
	n.ComputeID()
	return n
}

// TestEndToEndThroughSOCKS5Upstream 走完整链路：
// 客户端 → mixed 入站 → 运行时选路 → socks5 上游 → echo。
func TestEndToEndThroughSOCKS5Upstream(t *testing.T) {
	up, closeUp := miniSocks5(t)
	defer closeUp()
	target := echo(t)
	s := buildServer(t, []model.Node{socks5Node(up)}, probeTarget(t))

	c, err := net.Dial("tcp", s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))

	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if len(line) < 12 || line[:12] != "HTTP/1.1 200" {
		t.Fatalf("应答异常: %q", line)
	}
	// 读完响应头
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if l == "\r\n" {
			break
		}
	}

	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "ping" {
		t.Fatalf("回显不一致: %q", buf)
	}
}

// TestDialRetrySkipsDeadNode 验证 dial_retry：探测通过的节点在运行期挂掉时，
// 连接会顺延到下一个候选，而不是直接失败。
func TestDialRetrySkipsDeadNode(t *testing.T) {
	up, closeUp := miniSocks5(t)
	t.Cleanup(closeUp)
	deadAddr, closeDead := miniSocks5(t)
	target := echo(t)

	dead := socks5Node(deadAddr)
	live := socks5Node(up)
	s := buildServer(t, []model.Node{dead, live}, probeTarget(t))
	// 探测阶段两条路径都通过；现在让 dead 挂掉，模拟运行期失联。
	closeDead()

	c, err := s.Dial(context.Background(), "tcp", target)
	if err != nil {
		t.Fatalf("应在可用候选上成功: %v", err)
	}
	defer c.Close()
	c.Write([]byte("ok"))
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "ok" {
		t.Fatalf("回显不一致: %q", buf)
	}
}

// fakeStaleOutbound 模拟缓存里已失效的长连接出站：第一次拨号必失败，
// 并记录是否被 Close（淘汰）。
type fakeStaleOutbound struct {
	dialErr error
	closed  bool
}

func (f *fakeStaleOutbound) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, f.dialErr
}
func (f *fakeStaleOutbound) SupportsUDP() bool { return false }
func (f *fakeStaleOutbound) Close() error      { f.closed = true; return nil }

// TestDialEvictsStaleOutboundAndRetries 验证：缓存出站拨号失败时立即淘汰，
// 并用新出站当场重试成功（对应 hy2 QUIC 空闲断开后探测通过、真实流量全失败的故障）。
func TestDialEvictsStaleOutboundAndRetries(t *testing.T) {
	up, closeUp := miniSocks5(t)
	defer closeUp()
	target := echo(t)
	s := buildServer(t, []model.Node{socks5Node(up)}, probeTarget(t))

	nodes := s.pool.Active()
	if len(nodes) != 1 {
		t.Fatalf("应有 1 个节点，实际 %d", len(nodes))
	}
	stale := &fakeStaleOutbound{dialErr: errors.New("connection closed: timeout: no recent network activity")}
	s.mu.Lock()
	s.cache[nodes[0].ID] = cachedOutbound{o: stale, node: nodes[0]}
	s.mu.Unlock()

	c, err := s.Dial(context.Background(), "tcp", target)
	if err != nil {
		t.Fatalf("淘汰失效缓存并用新出站重试后应成功: %v", err)
	}
	defer c.Close()
	if !stale.closed {
		t.Fatal("拨号失败的缓存出站应被关闭并淘汰")
	}

	c.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "ping" {
		t.Fatalf("回显不一致: %q", buf)
	}
}

// TestKickSoonThrottled 验证程序自发 Kick 有最小间隔，窗口内不重复触发。
func TestKickSoonThrottled(t *testing.T) {
	up, closeUp := miniSocks5(t)
	defer closeUp()
	s := buildServer(t, []model.Node{socks5Node(up)}, probeTarget(t))

	s.kickSoon("default")
	s.mu.Lock()
	first := s.kickAt["default"]
	s.mu.Unlock()
	if first.IsZero() {
		t.Fatal("首次 Kick 应记录时间")
	}

	time.Sleep(20 * time.Millisecond)
	s.kickSoon("default")
	s.mu.Lock()
	second := s.kickAt["default"]
	s.mu.Unlock()
	if !second.Equal(first) {
		t.Fatal("节流窗口内不应重复记录 Kick 时间")
	}

	s.mu.Lock()
	s.kickAt["default"] = time.Now().Add(-kickMinInterval - time.Second)
	s.mu.Unlock()
	s.kickSoon("default")
	s.mu.Lock()
	third := s.kickAt["default"]
	s.mu.Unlock()
	if !third.After(first) {
		t.Fatal("超过最小间隔后应允许再次 Kick")
	}
}

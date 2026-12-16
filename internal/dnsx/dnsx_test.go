package dnsx

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestFakeIPAllocateAndReverse(t *testing.T) {
	f, err := NewFakeIP("198.18.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	a1 := f.Allocate("www.google.com")
	a2 := f.Allocate("www.google.com")
	b := f.Allocate("www.baidu.com")
	if a1 != a2 {
		t.Fatalf("同一域名应得到同一地址: %v vs %v", a1, a2)
	}
	if a1 == b {
		t.Fatalf("不同域名不应得到同一地址")
	}
	if !f.Contains(a1) {
		t.Fatalf("%v 应落在 fake-ip 网段", a1)
	}
	if d, ok := f.Reverse(a1); !ok || d != "www.google.com" {
		t.Fatalf("反查失败: %q %v", d, ok)
	}
	if f.Len() != 2 {
		t.Fatalf("条数应为 2，实际 %d", f.Len())
	}
}

func TestFakeIPEviction(t *testing.T) {
	f, err := NewFakeIP("198.18.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	f.max = 3
	ips := []netip.Addr{}
	for _, d := range []string{"a.com", "b.com", "c.com", "d.com"} {
		ips = append(ips, f.Allocate(d))
	}
	if f.Len() != 3 {
		t.Fatalf("上限应为 3，实际 %d", f.Len())
	}
	if _, ok := f.Reverse(ips[0]); ok {
		t.Fatalf("最早的映射应被淘汰")
	}
}

func buildQuery(t *testing.T, name string, qtype uint16) []byte {
	t.Helper()
	buf := make([]byte, 12)
	binary.BigEndian.PutUint16(buf[0:], 0x1234)
	binary.BigEndian.PutUint16(buf[4:], 1)
	for _, label := range splitLabels(name) {
		buf = append(buf, byte(len(label)))
		buf = append(buf, label...)
	}
	buf = append(buf, 0)
	buf = binary.BigEndian.AppendUint16(buf, qtype)
	buf = binary.BigEndian.AppendUint16(buf, ClassIN)
	return buf
}

func splitLabels(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '.' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func TestServerAnswerA(t *testing.T) {
	f, _ := NewFakeIP("")
	s := NewServer(f, false, "", nil)
	resp, ok := s.HandleQuery(buildQuery(t, "www.google.com", TypeA))
	if !ok {
		t.Fatal("应能解析查询")
	}
	if got := binary.BigEndian.Uint16(resp[0:]); got != 0x1234 {
		t.Fatalf("id 未回填: %x", got)
	}
	if an := binary.BigEndian.Uint16(resp[6:]); an != 1 {
		t.Fatalf("ANCOUNT 应为 1，实际 %d", an)
	}
	// 最后 4 字节是 A 记录地址
	ip := netip.AddrFrom4([4]byte{resp[len(resp)-4], resp[len(resp)-3], resp[len(resp)-2], resp[len(resp)-1]})
	if !f.Contains(ip) {
		t.Fatalf("回答地址 %v 不在 fake-ip 网段", ip)
	}
	if d, _ := f.Reverse(ip); d != "www.google.com" {
		t.Fatalf("反查应得到域名，实际 %q", d)
	}
}

// fakeUpstream 起一个只回固定响应的 UDP DNS 上游，用来验证 AAAA 转发。
func fakeUpstream(t *testing.T, reply []byte) (string, func()) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 12 {
				continue
			}
			out := make([]byte, len(reply))
			copy(out, reply)
			binary.BigEndian.PutUint16(out[0:], binary.BigEndian.Uint16(buf[0:]))
			_, _ = pc.WriteTo(out, from)
		}
	}()
	return pc.LocalAddr().String(), func() { pc.Close() }
}

func TestServerAAAAForwardedToUpstream(t *testing.T) {
	f, _ := NewFakeIP("")
	s := NewServer(f, true, "", nil)

	q := buildQuery(t, "ipv6.example.com", TypeAAAA)
	reply := make([]byte, 12)
	binary.BigEndian.PutUint16(reply[2:], 0x8180)
	binary.BigEndian.PutUint16(reply[4:], 1)
	binary.BigEndian.PutUint16(reply[6:], 1)
	// 问题段与请求一致，再补一条 AAAA 记录
	reply = append(reply, q[12:]...)
	reply = append(reply, 0xC0, 0x0C)
	reply = binary.BigEndian.AppendUint16(reply, TypeAAAA)
	reply = binary.BigEndian.AppendUint16(reply, ClassIN)
	reply = binary.BigEndian.AppendUint32(reply, 30)
	reply = binary.BigEndian.AppendUint16(reply, 16)
	reply = append(reply, netip.MustParseAddr("2001:db8::1").AsSlice()...)

	addr, stop := fakeUpstream(t, reply)
	defer stop()
	s.SetUpstream([]string{addr}, time.Second)

	resp, ok := s.HandleQuery(q)
	if !ok {
		t.Fatal("应能转发 AAAA")
	}
	if an := binary.BigEndian.Uint16(resp[6:]); an != 1 {
		t.Fatalf("ANCOUNT 应为 1，实际 %d", an)
	}
	if binary.BigEndian.Uint16(resp[0:]) != 0x1234 {
		t.Fatalf("ID 应与请求一致")
	}
}

func TestServerAAAAEmptyWhenIPv6Off(t *testing.T) {
	f, _ := NewFakeIP("")
	s := NewServer(f, false, "", nil)
	resp, ok := s.HandleQuery(buildQuery(t, "www.google.com", TypeAAAA))
	if !ok {
		t.Fatal("应能解析查询")
	}
	if an := binary.BigEndian.Uint16(resp[6:]); an != 0 {
		t.Fatalf("AAAA 应为空应答，ANCOUNT=%d", an)
	}
	if len(resp) != 12+len("www.google.com")+2+4 {
		// 只保留头部 + 问题段
		if len(resp) != 12+17 {
			t.Fatalf("响应长度异常: %d", len(resp))
		}
	}
}

// 没有 TUN 接住 fake-ip 时，A 查询必须是上游的真实地址，否则把系统 DNS 指向
// 本机就等于把域名解析成不可达地址（Windows 版本一直是这个场景）。
func TestServerRealModeForwardsA(t *testing.T) {
	f, _ := NewFakeIP("")
	s := NewServer(f, false, "", nil)
	s.SetRealMode(true)

	q := buildQuery(t, "real.example.com", TypeA)
	reply := make([]byte, 12)
	binary.BigEndian.PutUint16(reply[2:], 0x8180)
	binary.BigEndian.PutUint16(reply[4:], 1)
	binary.BigEndian.PutUint16(reply[6:], 1)
	reply = append(reply, q[12:]...)
	reply = append(reply, 0xC0, 0x0C)
	reply = binary.BigEndian.AppendUint16(reply, TypeA)
	reply = binary.BigEndian.AppendUint16(reply, ClassIN)
	reply = binary.BigEndian.AppendUint32(reply, 30)
	reply = binary.BigEndian.AppendUint16(reply, 4)
	reply = append(reply, netip.MustParseAddr("93.184.216.34").AsSlice()...)

	addr, stop := fakeUpstream(t, reply)
	defer stop()
	s.SetUpstream([]string{addr}, time.Second)

	resp, ok := s.HandleQuery(q)
	if !ok {
		t.Fatal("real 模式下应转发 A 查询")
	}
	if an := binary.BigEndian.Uint16(resp[6:]); an != 1 {
		t.Fatalf("ANCOUNT 应为 1，实际 %d", an)
	}
	ip := netip.AddrFrom4([4]byte{resp[len(resp)-4], resp[len(resp)-3], resp[len(resp)-2], resp[len(resp)-1]})
	if f.Contains(ip) {
		t.Fatalf("real 模式不该返回 fake-ip，实际 %v", ip)
	}
	if ip.String() != "93.184.216.34" {
		t.Fatalf("应原样返回上游地址，实际 %v", ip)
	}
	if f.Len() != 0 {
		t.Fatalf("real 模式不该分配 fake-ip，实际 %d 条", f.Len())
	}
}

func TestServerRejectsMultiQuestion(t *testing.T) {
	f, _ := NewFakeIP("")
	s := NewServer(f, false, "", nil)
	q := buildQuery(t, "a.com", TypeA)
	binary.BigEndian.PutUint16(q[4:], 2)
	if _, ok := s.HandleQuery(q); ok {
		t.Fatal("多问题查询应被拒绝")
	}
}

func TestParseQuestionRejectsCompressed(t *testing.T) {
	q := buildQuery(t, "a.com", TypeA)
	q[12] = 0xC0
	if _, _, _, _, _, err := parseQuestion(q); err == nil {
		t.Fatal("问题段压缩指针应被拒绝")
	}
}

// 集成测试：真的监听 UDP 并收一条查询，覆盖 Serve 的收发路径。
func TestServeUDP(t *testing.T) {
	f, _ := NewFakeIP("")
	// 先占一个随机端口拿到地址，再交给 Server 监听。
	probe, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip("无法监听:", err)
	}
	addr := probe.LocalAddr().String()
	probe.Close()

	s := NewServer(f, false, addr, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Serve(ctx)

	// Serve 是异步绑端口，这里要重试：窗口期内发出查询会收到 ICMP 端口不可达
	// （表现为 connection refused），CI 上尤其容易撞上。
	query := buildQuery(t, "www.youtube.com", TypeA)
	buf := make([]byte, 512)
	deadline := time.Now().Add(3 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		conn, err := net.Dial("udp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(300 * time.Millisecond))
		_, werr := conn.Write(query)
		n, rerr := conn.Read(buf)
		conn.Close()
		if werr == nil && rerr == nil {
			if n < 12 || binary.BigEndian.Uint16(buf[6:]) != 1 {
				t.Fatalf("响应异常: %x", buf[:n])
			}
			return
		}
		if rerr != nil {
			lastErr = rerr
		} else {
			lastErr = werr
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("未收到 DNS 响应: %v", lastErr)
}

func TestFallbackAddrs(t *testing.T) {
	// 通配地址给出候选，最后一项一定是 loopback，端口保持不变
	for _, in := range []string{"0.0.0.0:53", ":53", "[::]:53"} {
		got := fallbackAddrs(in)
		if len(got) == 0 {
			t.Fatalf("fallbackAddrs(%q) 为空", in)
		}
		if last := got[len(got)-1]; last != "127.0.0.1:53" {
			t.Fatalf("fallbackAddrs(%q) 末项 = %q，期望 127.0.0.1:53", in, last)
		}
	}
	// 具体地址不再回退
	for _, in := range []string{"127.0.0.1:53", "127.0.0.53:53", "192.168.1.2:53", "garbage"} {
		if got := fallbackAddrs(in); got != nil {
			t.Fatalf("fallbackAddrs(%q) = %v，期望 nil", in, got)
		}
	}
}

func TestIsVirtualIface(t *testing.T) {
	for _, n := range []string{"veth1", "docker0", "br-abc", "virbr0", "seno0", "tailscale0"} {
		if !isVirtualIface(n) {
			t.Fatalf("%q 应视为虚拟网卡", n)
		}
	}
	for _, n := range []string{"eth0", "wlan0", "enp3s0"} {
		if isVirtualIface(n) {
			t.Fatalf("%q 不应视为虚拟网卡", n)
		}
	}
}

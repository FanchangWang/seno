package tun

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

func ap(s string, port uint16) netip.AddrPort {
	return netip.AddrPortFrom(netip.MustParseAddr(s), port)
}

func TestBuildUDP(t *testing.T) {
	src := ap("203.0.113.7", 40000)
	dst := ap("1.1.1.1", 53)
	pkt := buildUDP(src, dst, []byte("hello"))
	if len(pkt) != 20+8+5 {
		t.Fatalf("长度 = %d", len(pkt))
	}
	if pkt[0] != 0x45 || pkt[9] != ipProtoUDP {
		t.Fatalf("IP 头非法: %x %x", pkt[0], pkt[9])
	}
	if got := binary.BigEndian.Uint16(pkt[2:]); got != uint16(len(pkt)) {
		t.Fatalf("总长度 = %d", got)
	}
	if checksum(pkt[:20]) != 0 {
		t.Fatalf("IP 校验和错误")
	}
	if binary.BigEndian.Uint16(pkt[20:]) != 40000 || binary.BigEndian.Uint16(pkt[22:]) != 53 {
		t.Fatalf("UDP 端口错误")
	}
	if binary.BigEndian.Uint16(pkt[24:]) != 13 {
		t.Fatalf("UDP 长度 = %d", binary.BigEndian.Uint16(pkt[24:]))
	}
	if string(pkt[28:]) != "hello" {
		t.Fatalf("载荷错误: %q", pkt[28:])
	}
}

func TestBuildICMPUnreachable(t *testing.T) {
	client := ap("198.18.0.5", 55555)
	target := ap("93.184.216.34", 443)
	pkt := buildICMPUnreachable(client, target, 20+8+100)
	if len(pkt) != 56 {
		t.Fatalf("长度 = %d", len(pkt))
	}
	if pkt[0] != 0x45 || pkt[9] != ipProtoICMP {
		t.Fatalf("外层 IP 头非法")
	}
	// 回程方向：源 = 原目标，目的 = 原客户端
	if netip.AddrFrom4([4]byte(pkt[12:16])) != target.Addr() {
		t.Fatalf("回程源地址错误")
	}
	if netip.AddrFrom4([4]byte(pkt[16:20])) != client.Addr() {
		t.Fatalf("回程目的地址错误")
	}
	if pkt[20] != icmpDstUnreach || pkt[21] != icmpPortUnreac {
		t.Fatalf("ICMP 类型/代码错误: %d/%d", pkt[20], pkt[21])
	}
	if checksum(pkt[20:]) != 0 {
		t.Fatalf("ICMP 校验和错误")
	}
	inner := pkt[28:]
	if checksum(inner[:20]) != 0 {
		t.Fatalf("内层 IP 校验和错误")
	}
	if binary.BigEndian.Uint16(inner[20:]) != client.Port() || binary.BigEndian.Uint16(inner[22:]) != target.Port() {
		t.Fatalf("内层 UDP 端口错误")
	}
	if got := binary.BigEndian.Uint16(inner[24:]); got != 108 {
		t.Fatalf("内层 UDP 长度 = %d", got)
	}
}

func TestBuildRejectsIPv6(t *testing.T) {
	v6 := ap("2001:db8::1", 80)
	if buildUDP(v6, ap("1.1.1.1", 53), []byte("x")) != nil {
		t.Fatal("IPv6 UDP 应返回 nil")
	}
	if buildICMPUnreachable(v6, ap("1.1.1.1", 53), 28) != nil {
		t.Fatal("IPv6 ICMP 应返回 nil")
	}
}

// 报文构造：TUN 侧需要主动写回两类报文。
//   - UDP/53 应答：TUN 内硬编码 DNS 的请求由本机 dnsx 应答；
//   - ICMP 目的端口不可达：第一版不转发 UDP，回错误让应用立刻失败而不是等超时（需求 7.4）。
//
// 第一版只处理 IPv4；IPv6 包由调用方丢弃。
package tun

import (
	"encoding/binary"
	"net/netip"
)

const (
	ipProtoICMP = 1
	ipProtoUDP  = 17

	icmpDstUnreach = 3
	icmpPortUnreac = 3
)

// buildUDP 构造一个 IPv4 UDP 报文，src 为发送方、dst 为接收方。
// 地址不是 IPv4 或端口为 0 时返回 nil。
func buildUDP(src, dst netip.AddrPort, payload []byte) []byte {
	if !src.Addr().Is4() || !dst.Addr().Is4() || src.Port() == 0 || dst.Port() == 0 {
		return nil
	}
	total := 20 + 8 + len(payload)
	pkt := make([]byte, total)

	// IPv4 头
	pkt[0] = 0x45
	pkt[1] = 0
	binary.BigEndian.PutUint16(pkt[2:], uint16(total))
	binary.BigEndian.PutUint16(pkt[4:], 0) // id
	binary.BigEndian.PutUint16(pkt[6:], 0) // flags/frag
	pkt[8] = 64
	pkt[9] = ipProtoUDP
	copy(pkt[12:16], src.Addr().AsSlice())
	copy(pkt[16:20], dst.Addr().AsSlice())
	binary.BigEndian.PutUint16(pkt[10:], checksum(pkt[:20]))

	// UDP 头
	udpOff := 20
	binary.BigEndian.PutUint16(pkt[udpOff:], src.Port())
	binary.BigEndian.PutUint16(pkt[udpOff+2:], dst.Port())
	binary.BigEndian.PutUint16(pkt[udpOff+4:], uint16(8+len(payload)))
	copy(pkt[udpOff+8:], payload)
	// UDP 校验和：IPv4 下 0 表示不校验，接收方接受。
	binary.BigEndian.PutUint16(pkt[udpOff+6:], 0)
	return pkt
}

// buildICMPUnreachable 构造 ICMPv4 目的端口不可达报文。
// src/dst 是收到的那个 UDP 报文的地址（即回程方向相反），innerLen 是该 UDP 数据报的总长度。
// ICMP 只引用内层 IP 头 + 8 字节，够内核匹配 socket。
func buildICMPUnreachable(src, dst netip.AddrPort, innerLen int) []byte {
	if !src.Addr().Is4() || !dst.Addr().Is4() {
		return nil
	}
	if innerLen < 28 {
		innerLen = 28
	}
	total := 20 + 8 + 20 + 8
	pkt := make([]byte, total)

	pkt[0] = 0x45
	binary.BigEndian.PutUint16(pkt[2:], uint16(total))
	pkt[8] = 64
	pkt[9] = ipProtoICMP
	// 回程：源是原 UDP 的目标，目的是原 UDP 的源。
	copy(pkt[12:16], dst.Addr().AsSlice())
	copy(pkt[16:20], src.Addr().AsSlice())
	binary.BigEndian.PutUint16(pkt[10:], checksum(pkt[:20]))

	// ICMP 头
	icmpOff := 20
	pkt[icmpOff] = icmpDstUnreach
	pkt[icmpOff+1] = icmpPortUnreac
	// rest 4 字节为 0（未使用）

	// 内层 IP 头（原 UDP 数据报）
	in := pkt[icmpOff+8:]
	in[0] = 0x45
	binary.BigEndian.PutUint16(in[2:], uint16(innerLen))
	in[8] = 64
	in[9] = ipProtoUDP
	copy(in[12:16], src.Addr().AsSlice())
	copy(in[16:20], dst.Addr().AsSlice())
	binary.BigEndian.PutUint16(in[10:], checksum(in[:20]))

	// 内层 UDP 头
	udp := in[20:]
	binary.BigEndian.PutUint16(udp[0:], src.Port())
	binary.BigEndian.PutUint16(udp[2:], dst.Port())
	binary.BigEndian.PutUint16(udp[4:], uint16(8+innerLen-28))

	binary.BigEndian.PutUint16(pkt[icmpOff+2:], checksum(pkt[icmpOff:]))
	return pkt
}

// checksum 计算 RFC 1071 校验和。
func checksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum > 0xffff {
		sum = (sum >> 16) + (sum & 0xffff)
	}
	return ^uint16(sum)
}

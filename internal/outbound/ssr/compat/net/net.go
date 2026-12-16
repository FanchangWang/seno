// Package net 提供 SSR 协议层用到的 EnhancePacketConn 接口声明。
// 第一版不做 UDP，这里的实现只为让移植代码通过编译；调用路径不会到达。
package net

import "net"

type EnhancePacketConn interface {
	net.PacketConn
	WaitReadFrom() (data []byte, put func(), addr net.Addr, err error)
}

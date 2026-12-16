// 移植自 mihomo transport/hysteria/transport（GPL-3.0），
// 只保留本项目需要的 UDP 传输，去掉 faketcp / wechat-video 两种形态。
package transport

import (
	"crypto/tls"
	"fmt"
	"net"
	"time"

	obfsPkg "github.com/FanchangWang/seno/internal/outbound/hy1/obfs"
	"github.com/FanchangWang/seno/internal/outbound/hy1/udp"
	"github.com/FanchangWang/seno/internal/outbound/hy1/utils"

	"github.com/apernet/quic-go"
)

type ClientTransport struct{}

func (ct *ClientTransport) quicPacketConn(proto string, rAddr net.Addr, serverPorts string, obfs obfsPkg.Obfuscator, hopInterval time.Duration, dialer utils.PacketDialer) (net.PacketConn, error) {
	server := rAddr.String()
	if len(proto) == 0 || proto == "udp" {
		conn, err := dialer.ListenPacket(rAddr)
		if err != nil {
			return nil, err
		}
		if serverPorts != "" {
			return udp.NewObfsUDPHopClientPacketConn(server, serverPorts, hopInterval, obfs, dialer)
		}
		if obfs != nil {
			return udp.NewObfsUDPConn(conn, obfs), nil
		}
		return conn, nil
	}
	return nil, fmt.Errorf("不支持的 hysteria 传输: %s", proto)
}

func (ct *ClientTransport) QUICDial(proto string, server string, serverPorts string, tlsConfig *tls.Config, quicConfig *quic.Config, obfs obfsPkg.Obfuscator, hopInterval time.Duration, dialer utils.PacketDialer) (*quic.Conn, error) {
	serverUDPAddr, err := dialer.RemoteAddr(server)
	if err != nil {
		return nil, err
	}

	pktConn, err := ct.quicPacketConn(proto, serverUDPAddr, serverPorts, obfs, hopInterval, dialer)
	if err != nil {
		return nil, err
	}

	// 不能在这里 defer pktConn.Close()：Dial 返回后连接仍在用这个 UDP socket，
	// 立刻关掉会把后续所有收发包一起断掉（表现是握手成功但读写全部超时）。
	// socket 的生命周期交给下面监听 qs.Context() 的清理协程。
	tr := &quic.Transport{Conn: pktConn}
	qs, err := tr.Dial(dialer.Context(), serverUDPAddr, tlsConfig, quicConfig)
	if err != nil {
		_ = pktConn.Close()
		return nil, err
	}
	go func() {
		// 连接结束后释放 transport，避免 UDP socket 泄漏
		<-qs.Context().Done()
		_ = tr.Close()
	}()
	return qs, nil
}

package outbound

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	"github.com/FanchangWang/seno/internal/outbound/ssr/obfs"
	"github.com/FanchangWang/seno/internal/outbound/ssr/protocol"
	"github.com/FanchangWang/seno/internal/outbound/ssr/shadow"
)

// shadowsocksr 出站：obfs → 流加密 → 协议插件 → socks5 地址头。
// 顺序与 mihomo 一致（obfs 最内层，协议最外层）。
type shadowsocksr struct {
	n        *model.Node
	dial     *netx.Dialer
	cipher   shadow.Cipher
	key      []byte
	obfs     obfs.Obfs
	protocol protocol.Protocol
}

func NewShadowsocksR(n *model.Node, dial *netx.Dialer) (Outbound, error) {
	ciph, key, err := shadow.PickCipher(n.Method, n.Password)
	if err != nil {
		return nil, err
	}
	ivSize := 0
	if ciph != nil {
		ivSize = ciph.IVSize()
	}

	obfsName := n.SSRObfs
	if obfsName == "" {
		obfsName = "plain"
	}
	ob, overhead, err := obfs.PickObfs(obfsName, &obfs.Base{
		Host:   n.Server,
		Port:   n.Port,
		Key:    key,
		IVSize: ivSize,
		Param:  n.SSRObfsParam,
	})
	if err != nil {
		return nil, err
	}

	protoName := n.SSRProtocol
	if protoName == "" {
		protoName = "origin"
	}
	var protoParam string
	if !strings.EqualFold(protoName, "origin") {
		protoParam = n.SSRProtocolParam
	}
	p, err := protocol.PickProtocol(protoName, &protocol.Base{
		Key:      key,
		Overhead: overhead,
		Param:    protoParam,
	})
	if err != nil {
		return nil, err
	}

	return &shadowsocksr{n: n, dial: dial, cipher: ciph, key: key, obfs: ob, protocol: p}, nil
}

func (s *shadowsocksr) SupportsUDP() bool { return false }
func (s *shadowsocksr) Close() error      { return nil }

func (s *shadowsocksr) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, fmt.Errorf("ssr 第一版只支持 tcp，收到 %s", network)
	}
	raw, err := s.dial.DialContext(ctx, "tcp", net.JoinHostPort(s.n.Server, strconv.Itoa(s.n.Port)))
	if err != nil {
		return nil, err
	}

	var c net.Conn = raw
	if s.obfs != nil {
		c = s.obfs.StreamConn(c)
	}
	var iv []byte
	if s.cipher != nil {
		sc := shadow.NewConn(c, s.cipher)
		iv, err = sc.ObtainWriteIV()
		if err != nil {
			raw.Close()
			return nil, err
		}
		c = sc
	}
	c = s.protocol.StreamConn(c, iv)
	if _, err := c.Write(socksAddr(addr)); err != nil {
		raw.Close()
		return nil, err
	}
	return c, nil
}

var _ Outbound = (*shadowsocksr)(nil)

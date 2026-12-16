package outbound

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	"github.com/FanchangWang/seno/internal/outbound/snell"
)

// snell 出站：记录层在 internal/outbound/snell 里（移植自 mihomo），
// 这里只负责节点字段到协议参数的映射与生命周期。
// 第一版不支持 simple-obfs / reuse / userKey，遇到时明确报错。
type snellOut struct {
	n       *model.Node
	dial    *netx.Dialer
	psk     []byte
	version int
	mode    snell.V6Mode
}

func NewSnell(n *model.Node, dial *netx.Dialer) (Outbound, error) {
	if n.PSK == "" {
		return nil, fmt.Errorf("snell 缺 psk")
	}
	version := n.Version
	if version == 0 {
		version = snell.Version1
	}
	// v5 服务端向后兼容 v4 客户端，mihomo 也按 v4 处理。
	if version == snell.Version5 {
		version = snell.Version4
	}
	if version < snell.Version1 || version > snell.Version6 {
		return nil, fmt.Errorf("snell 版本 %d 不支持", n.Version)
	}
	if n.Obfs != "" && !strings.EqualFold(n.Obfs, "none") {
		return nil, fmt.Errorf("snell obfs %q 尚未实现", n.Obfs)
	}
	mode := snell.V6ModeDefault
	if version == snell.Version6 {
		var err error
		mode, err = snell.ParseV6Mode("")
		if err != nil {
			return nil, err
		}
	}
	return &snellOut{
		n:       n,
		dial:    dial,
		psk:     []byte(n.PSK),
		version: version,
		mode:    mode,
	}, nil
}

func (s *snellOut) SupportsUDP() bool { return false }
func (s *snellOut) Close() error      { return nil }

func (s *snellOut) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, fmt.Errorf("snell 第一版只支持 tcp，收到 %s", network)
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, err
	}

	raw, err := s.dial.DialContext(ctx, "tcp", net.JoinHostPort(s.n.Server, strconv.Itoa(s.n.Port)))
	if err != nil {
		return nil, err
	}
	conn, err := snell.StreamConn(raw, s.psk, s.version, s.mode)
	if err != nil {
		raw.Close()
		return nil, err
	}
	if err := snell.WriteHeader(conn, host, uint16(port), s.version, false); err != nil {
		raw.Close()
		return nil, err
	}
	return conn, nil
}

var _ Outbound = (*snellOut)(nil)

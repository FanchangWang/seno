package outbound

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"

	mieruclient "github.com/enfein/mieru/v3/apis/client"
	mierucommon "github.com/enfein/mieru/v3/apis/common"
	mierumodel "github.com/enfein/mieru/v3/apis/model"
	mierupb "github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	"google.golang.org/protobuf/proto"
)

// mieru 直接用官方 SDK（github.com/enfein/mieru/v3），不移植协议代码：
// 该库本身就是给第三方集成的，客户端生命周期与拨号接口都不依赖 mihomo 的运行时。
// 第一版只做 TCP 传输与 TCP 目标；UDP 目标不在阶段三范围。
type mieru struct {
	n    *model.Node
	dial *netx.Dialer

	client  mieruclient.Client
	mu      sync.Mutex
	started bool
}

func NewMieru(n *model.Node, dial *netx.Dialer) (Outbound, error) {
	if n.Username == "" || n.Password == "" {
		return nil, fmt.Errorf("mieru 缺 username/password")
	}
	cfg, err := buildMieruConfig(n)
	if err != nil {
		return nil, err
	}
	c := mieruclient.NewClient()
	if err := c.Store(cfg); err != nil {
		return nil, fmt.Errorf("mieru 配置无效: %w", err)
	}
	return &mieru{n: n, dial: dial, client: c}, nil
}

func (m *mieru) SupportsUDP() bool { return false }

func (m *mieru) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started && m.client.IsRunning() {
		return m.client.Stop()
	}
	return nil
}

func (m *mieru) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, fmt.Errorf("mieru 第一版只支持 tcp，收到 %s", network)
	}
	if err := m.ensureStarted(); err != nil {
		return nil, err
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, err
	}
	spec := mierumodel.NetAddrSpec{Net: "tcp"}
	if ip := net.ParseIP(host); ip != nil {
		spec.AddrSpec = mierumodel.AddrSpec{IP: ip, Port: port}
	} else {
		spec.AddrSpec = mierumodel.AddrSpec{FQDN: host, Port: port}
	}
	c, err := m.client.DialContext(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("mieru 拨号 %s 失败: %w", addr, err)
	}
	return c, nil
}

func (m *mieru) ensureStarted() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started {
		return nil
	}
	// 客户端配置里补上我们自己的拨号器：直连服务器时也要走 netx（Linux 上带 SO_MARK）。
	cfg, err := m.client.Load()
	if err != nil {
		return err
	}
	cfg.Dialer = mieruDialer{d: m.dial}
	if cfg.Resolver == nil {
		cfg.Resolver = mieruResolver{}
	}
	if err := m.client.Store(cfg); err != nil {
		return err
	}
	if err := m.client.Start(); err != nil {
		return fmt.Errorf("mieru 客户端启动失败: %w", err)
	}
	m.started = true
	return nil
}

type mieruDialer struct{ d *netx.Dialer }

func (m mieruDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return m.d.DialContext(ctx, network, address)
}

// mieruResolver 只在服务器是域名时被调用；解析结果交给拨号器直连。
type mieruResolver struct{}

func (mieruResolver) LookupIP(ctx context.Context, network, host string) ([]net.IP, error) {
	if network != "ip" && network != "ip4" && network != "ip6" {
		network = "ip"
	}
	return net.DefaultResolver.LookupIP(ctx, network, host)
}

var (
	_ mierucommon.Dialer      = mieruDialer{}
	_ mierucommon.DNSResolver = mieruResolver{}
)

func buildMieruConfig(n *model.Node) (*mieruclient.ClientConfig, error) {
	transport := mierupb.TransportProtocol_TCP.Enum()
	if n.Transport != nil && strings.EqualFold(n.Transport.Type, "UDP") {
		transport = mierupb.TransportProtocol_UDP.Enum()
	}
	port := proto.Int32(int32(n.Port))
	binding := &mierupb.PortBinding{Protocol: transport}
	if n.Port > 0 {
		binding.Port = port
	}
	var endpoint *mierupb.ServerEndpoint
	if net.ParseIP(n.Server) != nil {
		endpoint = &mierupb.ServerEndpoint{
			IpAddress:    proto.String(n.Server),
			PortBindings: []*mierupb.PortBinding{binding},
		}
	} else {
		endpoint = &mierupb.ServerEndpoint{
			DomainName:   proto.String(n.Server),
			PortBindings: []*mierupb.PortBinding{binding},
		}
	}
	name := n.Name
	if name == "" {
		name = n.ID
	}
	profile := &mierupb.ClientProfile{
		ProfileName: proto.String(name),
		User: &mierupb.User{
			Name:     proto.String(n.Username),
			Password: proto.String(n.Password),
		},
		Servers: []*mierupb.ServerEndpoint{endpoint},
	}
	if n.Multiplexing != "" {
		if lv, ok := mierupb.MultiplexingLevel_value[n.Multiplexing]; ok {
			profile.Multiplexing = &mierupb.MultiplexingConfig{
				Level: mierupb.MultiplexingLevel(lv).Enum(),
			}
		} else {
			return nil, fmt.Errorf("mieru 多路复用级别 %q 无效", n.Multiplexing)
		}
	}
	return &mieruclient.ClientConfig{
		Profile: profile,
		// 服务器域名由我们自己的 resolver 解析，避免 SDK 走系统 DNS 时绕开 netx 的拨号规则。
		DNSConfig: &mierucommon.ClientDNSConfig{BypassDialerDNS: true},
	}, nil
}

var _ Outbound = (*mieru)(nil)

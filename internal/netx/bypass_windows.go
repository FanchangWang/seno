//go:build windows

// Windows 上的直连绕行：TUN 把默认路由抢走后，seno 自己连节点、查 DNS 的流量
// 也会被路由进 TUN，形成"抓自己—再抓自己"的环路。
//
// mihomo 在 Windows 上的做法是把出站 socket 钉在物理网卡上（IP_UNICAST_IF），
// 让这些连接不参与默认路由选路。这里照这个思路来：
//   - Setup 时问系统"去 8.8.8.8 走哪块网卡"，把索引记下来（此时 TUN 还没起来）；
//   - 每个出站连接在 connect 之前把 socket 绑到这块网卡。
package netx

import (
	"encoding/binary"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/metacubex/sing/common/control"

	"github.com/FanchangWang/seno/internal/config"
)

// ipUnicastIf / ipv6UnicastIf 是 Winsock 的"只走这块网卡"选项号。
const (
	ipProtoIPv6   = 41
	ipUnicastIf   = 31
	ipv6UnicastIf = 31
)

var (
	iphlpapi             = syscall.NewLazyDLL("iphlpapi.dll")
	procGetBestInterface = iphlpapi.NewProc("GetBestInterface")
)

// ifaceBypass 把出站连接钉到物理网卡。
type ifaceBypass struct {
	name  string // 配置里的 TUN 网卡名，用来防止把自己绑成出口
	mu    sync.RWMutex
	index int
	log   *slog.Logger
}

func newBypass(cfg config.TUN) Bypass {
	return &ifaceBypass{name: cfg.Name, index: -1}
}

func (b *ifaceBypass) Name() string {
	idx := b.current()
	if idx <= 0 {
		return "windows-iface(未绑定)"
	}
	return fmt.Sprintf("windows-iface(#%d)", idx)
}

func (b *ifaceBypass) current() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.index
}

// Setup 记住当前的物理出口网卡。必须在 TUN 起来之前调用，否则问到的会是 TUN 自己。
func (b *ifaceBypass) Setup(log *slog.Logger) error {
	b.log = log
	idx, err := bestInterfaceIndex()
	if err != nil {
		if log != nil {
			log.Warn("探测物理出口网卡失败，直连可能被 TUN 抓回形成环路（可手动填 tun.direct_interface）", "err", err)
		}
		return nil
	}
	name := ifaceName(idx)
	if b.name != "" && strings.EqualFold(name, b.name) {
		if log != nil {
			log.Warn("探测到的出口网卡就是 TUN 自己，跳过绑定", "iface", name, "index", idx)
		}
		return nil
	}
	b.mu.Lock()
	b.index = idx
	b.mu.Unlock()
	if log != nil {
		log.Info("直连出站绑定物理网卡", "iface", name, "index", idx)
	}
	return nil
}

func (b *ifaceBypass) Teardown() {}

// Control 在 connect 之前把 socket 钉到物理网卡。
// 绑不上不阻断连接：网络还能用（只是有环路风险），比直接连不上强。
func (b *ifaceBypass) Control(network, address string, c syscall.RawConn) error {
	idx := b.current()
	if idx <= 0 {
		return nil
	}
	return control.BindToInterface0(nil, c, network, address, "", idx, false)
}

// bestInterfaceIndex 问系统"去 8.8.8.8 走哪块网卡"。
func bestInterfaceIndex() (int, error) {
	var idx uint32
	// GetBestInterface 要的是网络字节序的 IPv4 地址。
	dst := binary.BigEndian.Uint32(netip.MustParseAddr("8.8.8.8").AsSlice())
	r, _, e := procGetBestInterface.Call(uintptr(dst), uintptr(unsafe.Pointer(&idx)))
	if r != 0 {
		return 0, fmt.Errorf("GetBestInterface: %w", e)
	}
	if idx == 0 {
		return 0, fmt.Errorf("GetBestInterface 返回 0")
	}
	return int(idx), nil
}

func ifaceName(idx int) string {
	if ifi, err := net.InterfaceByIndex(idx); err == nil {
		return ifi.Name
	}
	return ""
}

// ipv6Usable：Windows 上是否有 v6 出口交给系统路由决定。
func ipv6Usable() bool { return true }

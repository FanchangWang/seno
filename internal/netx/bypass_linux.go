//go:build linux

package netx

import (
	"bufio"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/FanchangWang/seno/internal/config"
)

// soMark 是 Linux 的 SO_MARK。syscall 包没有导出这个常量（只在 x/sys/unix 里），
// 为了避免为两个常量引入依赖，这里直接写字面量：SO_MARK = 36。
const soMark = 36

// routeTable 与需求一致：直连流量走独立路由表 100。
const routeTable = 100

// rulePriority 必须小于 sing-tun 的 IPRoute2RuleIndex（默认 9000），
// 否则直连流量会先命中 TUN 的规则、被重新抓回 TUN 形成环路。
const rulePriority = 100

// markBypass 用 fwmark + 独立路由表把直连流量导流到物理网卡，
// 避免 TUN 接管默认路由后把直连流量再抓回来。
type markBypass struct {
	mark    int
	iface   string // 为空表示自动探测
	table   int
	log     *slog.Logger
	added   []string // 记录实际执行的 ip 命令，便于精确回滚
	lastGW  string
	lastDev string
	stop    chan struct{} // 关闭后停止 IPv6 延迟补配的 goroutine
}

func newBypass(cfg config.TUN) Bypass {
	return &markBypass{mark: cfg.DirectMark, iface: cfg.DirectInterface, table: routeTable}
}

func (b *markBypass) Name() string { return fmt.Sprintf("linux-mark(0x%x)", b.mark) }

func (b *markBypass) Control(network, address string, c syscall.RawConn) error {
	if b.mark == 0 {
		return nil
	}
	var serr error
	if err := c.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soMark, b.mark)
	}); err != nil {
		return err
	}
	return serr
}

func (b *markBypass) Setup(log *slog.Logger) error {
	// 调用方传 nil 是合法的（单测就这么用）：拿默认 logger 顶上，
	// 否则 mark 为 0 的那条 warn 会直接空指针崩掉。
	if log == nil {
		log = slog.Default()
	}
	b.log = log
	if b.mark == 0 {
		log.Warn("direct_mark 为 0，直连出站不绕行 TUN，可能存在环路风险")
		return nil
	}
	dev, gw, err := b.resolveDev()
	if err != nil {
		return err
	}
	b.lastDev, b.lastGW = dev, gw
	if gw == "" {
		// 点到点链路可能没有网关，用 dev 直连即可。
		if err := b.ip("route", "replace", "default", "dev", dev, "table", strconv.Itoa(b.table)); err != nil {
			return err
		}
	} else {
		if err := b.ip("route", "replace", "default", "via", gw, "dev", dev, "table", strconv.Itoa(b.table)); err != nil {
			return err
		}
	}
	// 规则可能已被上一次运行（或另一个实例）建好，重复添加不算错误。
	if err := b.ip("rule", "add", "fwmark", fmt.Sprintf("0x%x", b.mark), "table", strconv.Itoa(b.table), "priority", strconv.Itoa(rulePriority)); err != nil && !strings.Contains(err.Error(), "File exists") {
		return err
	}
	// IPv6 也要单独复制一条默认路由：免费源里大量 hysteria2 节点是 IPv6 地址，
	// 打了 mark 的 IPv6 流量如果在独立表里找不到出口，握手会一直超时。
	//
	// 规则（rule）无条件先加：它只是一条"fwmark 命中时查 table 100"的指引，
	// table 100 里没有 v6 路由时不会比不加更糟，但少加就会让所有 v6 出站
	// 被 sing-tun 的 9002 规则抓回 TUN（源地址变成 fd00::1 的 ULA），
	// 表现为 "no recent network activity"（audit D-40）。
	b.stop = make(chan struct{})
	if err := b.ensureIPv6Rule(); err != nil {
		log.Warn("IPv6 直连规则添加失败，IPv6 节点可能不可用", "err", err.Error())
	}
	// 路由则需要真有 v6 出口才有意义；开机瞬间 RA 可能还没下发地址，
	// 所以失败后再异步补配几次。
	if b.copyDefaultRoute6(log) {
		log.Info("IPv6 直连绕行已就绪", "table", b.table)
	} else {
		go b.retryIPv6()
	}
	log.Info("直连绕行已就绪", "mark", fmt.Sprintf("0x%x", b.mark), "dev", dev, "gw", gw, "table", b.table)
	return nil
}

// ensureIPv6Rule 添加 v6 的 fwmark 规则；已存在视为成功。
func (b *markBypass) ensureIPv6Rule() error {
	if b.mark == 0 {
		return nil
	}
	err := b.ip("-6", "rule", "add", "fwmark", fmt.Sprintf("0x%x", b.mark), "table", strconv.Itoa(b.table), "priority", strconv.Itoa(rulePriority))
	if err != nil && !strings.Contains(err.Error(), "File exists") {
		return err
	}
	return nil
}

// copyDefaultRoute6 把物理网卡的 v6 默认路由复制到独立表。
// 返回 false 表示当前还不具备条件（无 v6 默认路由 / 无公网地址 / 复制失败）。
func (b *markBypass) copyDefaultRoute6(log *slog.Logger) bool {
	gw6, dev6, ok := defaultRoute6()
	if !ok || !hasGlobalIPv6(dev6) {
		return false
	}
	args := []string{"-6", "route", "replace", "default"}
	if gw6 != "" {
		args = append(args, "via", gw6)
	}
	args = append(args, "dev", dev6, "table", strconv.Itoa(b.table))
	if err := b.ip(args...); err != nil {
		log.Warn("IPv6 直连路由复制失败，IPv6 节点可能不可用", "err", err.Error())
		return false
	}
	return true
}

// retryIPv6 在启动后补配 v6 路由：有些机器开机时 RA 还没下发全局地址。
func (b *markBypass) retryIPv6() {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for i := 0; i < 3; i++ {
		select {
		case <-b.stop:
			return
		case <-t.C:
			if b.copyDefaultRoute6(b.log) {
				b.log.Info("IPv6 直连绕行延迟就绪", "table", b.table)
				return
			}
		}
	}
}

func (b *markBypass) Teardown() {
	if b.log == nil || b.mark == 0 {
		return
	}
	if b.stop != nil {
		// 幂等：重复关闭不会 panic（用 select 判断）。
		select {
		case <-b.stop:
		default:
			close(b.stop)
		}
	}
	// 逆序回滚，失败只记日志：退出路径不应该被清理失败阻塞。
	b.ipQuiet("rule", "del", "fwmark", fmt.Sprintf("0x%x", b.mark), "table", strconv.Itoa(b.table), "priority", strconv.Itoa(rulePriority))
	b.ipQuiet("-6", "rule", "del", "fwmark", fmt.Sprintf("0x%x", b.mark), "table", strconv.Itoa(b.table), "priority", strconv.Itoa(rulePriority))
	b.ipQuiet("route", "flush", "table", strconv.Itoa(b.table))
	b.ipQuiet("-6", "route", "flush", "table", strconv.Itoa(b.table))
}

// resolveDev 返回直连出口网卡与网关。
// direct_interface=auto 时读 IPv4 默认路由；否则用配置的网卡，网关仍从默认路由推断。
//
// 开机后头几秒 DHCP 可能还没把默认路由写好，此时直接报错会让 systemd 反复
// 重启整个进程（audit D-43）。这里最多等 30 秒，等不到才真正失败。
func (b *markBypass) resolveDev() (dev, gw string, err error) {
	deadline := time.Now().Add(resolveTimeout)
	for {
		defDev, defGW := defaultRoute()
		if b.iface != "" && b.iface != "auto" {
			dev = b.iface
			if dev == defDev {
				gw = defGW
			}
			if gw == "" {
				gw = gatewayOf(dev)
			}
			// 显式指定网卡时，点到点链路本来就可能没有网关，不必等。
			return dev, gw, nil
		}
		if defDev != "" {
			return defDev, defGW, nil
		}
		if time.Now().After(deadline) {
			return "", "", fmt.Errorf("等了 %s 仍未找到 IPv4 默认路由，无法确定直连出口；请显式配置 tun.direct_interface", resolveTimeout)
		}
		time.Sleep(2 * time.Second)
	}
}

// resolveTimeout 是等待默认路由就绪的上限。
const resolveTimeout = 30 * time.Second

func (b *markBypass) ip(args ...string) error {
	cmd := exec.Command("ip", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ip %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	b.log.Debug("ip 命令完成", "args", strings.Join(args, " "))
	return nil
}

func (b *markBypass) ipQuiet(args ...string) {
	cmd := exec.Command("ip", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		b.log.Warn("清理直连绕行失败", "args", strings.Join(args, " "), "err", err.Error(), "out", strings.TrimSpace(string(out)))
	}
}

// defaultRoute 解析 /proc/net/route，返回默认路由的出口网卡与网关。
// 该文件是十六进制小端表示，需要反转字节序。
func defaultRoute() (dev, gw string) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return "", ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Scan() // 跳过表头
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 3 {
			continue
		}
		if fields[1] != "00000000" {
			continue
		}
		return fields[0], hexLEToIP(fields[2])
	}
	return "", ""
}

func gatewayOf(dev string) string {
	d, g := defaultRoute()
	if d == dev {
		return g
	}
	return ""
}

// defaultRoute6 读系统 IPv6 默认路由（网关常是 fe80:: 链路本地地址）。
// 没有 IPv6 默认路由时返回 ok=false，调用方跳过即可。
func defaultRoute6() (gw, dev string, ok bool) {
	out, err := exec.Command("ip", "-6", "route", "show", "default").Output()
	if err != nil {
		return "", "", false
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "default" {
			continue
		}
		var via, d string
		for i := 0; i+1 < len(fields); i++ {
			switch fields[i] {
			case "via":
				via = fields[i+1]
			case "dev":
				d = fields[i+1]
			}
		}
		if d != "" {
			return via, d, true
		}
	}
	return "", "", false
}

// ipv6Usable 缓存"本机能否发出 IPv6 报文"的判断。
var (
	ipv6Once sync.Once
	ipv6OK   bool
)

func ipv6Usable() bool {
	ipv6Once.Do(func() { ipv6OK = hasGlobalIPv6("") })
	return ipv6OK
}

// hasGlobalIPv6 判断指定网卡上是否真有公网 IPv6 地址。
// 只认 scope global 已经不是充分条件：TUN 自己的 ULA 地址（fd00::1）
// 也是 scope global，用它判断"能发 v6"会让探测白白等待超时（audit D-40）。
// 这里显式排除回环、链路本地与 ULA(fc00::/7)。
func hasGlobalIPv6(dev string) bool {
	args := []string{"-6", "addr", "show", "scope", "global"}
	if dev != "" {
		args = append(args, "dev", dev)
	}
	out, err := exec.Command("ip", args...).Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "inet6" {
			continue
		}
		p, err := netip.ParsePrefix(fields[1])
		if err != nil {
			continue
		}
		a := p.Addr()
		if !a.Is6() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsPrivate() {
			continue
		}
		return true
	}
	return false
}

// hexLEToIP 把 /proc/net/route 里的小端十六进制地址转成点分十进制。
func hexLEToIP(h string) string {
	if len(h) != 8 {
		return ""
	}
	b := make([]byte, 4)
	for i := 0; i < 4; i++ {
		v, err := strconv.ParseUint(h[i*2:i*2+2], 16, 8)
		if err != nil {
			return ""
		}
		b[3-i] = byte(v)
	}
	return net.IP(b).String()
}

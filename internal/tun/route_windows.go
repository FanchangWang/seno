//go:build windows

package tun

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os/exec"
	"strings"

	singtun "github.com/metacubex/sing-tun"
	"golang.org/x/sys/windows"
)

// checkPlatform 检查起 TUN 的前置条件。
//
// Windows 上创建 wintun 适配器、改路由、改适配器 DNS 都需要管理员权限，
// 这里提前判定，避免把"拒绝访问"这种看不懂的 errno 抛给用户。
func checkPlatform() error {
	if windows.GetCurrentProcessToken().IsElevated() {
		return nil
	}
	return errors.New("Windows 上启用 TUN 需要管理员权限：请以管理员身份重新运行 seno（右键 → 以管理员身份运行，或用管理员终端启动）")
}

// dnsMode：Windows 必须把系统解析导进 TUN，否则 fake-ip 拿不到答案。
// 用 hijack 模式让适配器 DNS 指向我们自己（见 dnsServers）。
func dnsMode(autoRoute bool) string { return singtun.DNSModeHijack }

// dnsServers 返回写进 TUN 适配器的 DNS 地址。
//
// 返回 nil 让 sing-tun 用默认值：TUN 网段里的下一个地址（198.19.0.2，也是它配的网关）。
// 不能用 TUN 自己的地址（.1）：Windows 认为那是"本机地址"，查询根本不会发进适配器，
// 解析会悄悄回落到物理网卡的 DNS，fake-ip 就永远拿不到答案。
// 发往 .2 的 53 端口报文走网段内直连、被 wintun 收进协议栈，由 handler 交给本机 dnsx。
func dnsServers(gw netip.Addr) []netip.Addr { return nil }

// cleanupStale 清掉上一轮进程被强杀后残留在同名适配器上的默认路由。
// 残留的 0.0.0.0/0 指向一个没有进程接管的 wintun 适配器，整机直接断网。
func cleanupStale(name string, log *slog.Logger) {
	if name == "" {
		return
	}
	for _, fam := range []struct{ v, prefix string }{
		{"ipv4", "0.0.0.0/0"},
		{"ipv6", "::/0"},
	} {
		out, err := exec.Command("netsh", "interface", fam.v, "delete", "route",
			"prefix="+fam.prefix, "interface="+name, "store=active").CombinedOutput()
		if err == nil {
			if log != nil {
				log.Info("清理残留 TUN 默认路由", "family", fam.v, "iface", name)
			}
			continue
		}
		// 没有这条路由时 netsh 也返回非 0，属于正常情况；只有输出里带"拒绝访问"
		// 才值得提示——那说明权限不够，后面的步骤也会失败。
		if s := string(out); strings.Contains(s, "拒绝访问") || strings.Contains(strings.ToLower(s), "access is denied") {
			if log != nil {
				log.Warn("清理残留路由被拒绝，可能需要管理员权限", "family", fam.v, "err", strings.TrimSpace(s))
			}
		}
	}
}

// addRoute 让 fake-ip 网段走 TUN 适配器（netsh 对同一前缀重复添加会报错，先删后加）。
func addRoute(cidr, devName string) error {
	delRoute(cidr, devName)
	out, err := exec.Command("netsh", "interface", "ipv4", "add", "route",
		"prefix="+cidr, "interface="+devName, "metric=0", "store=active").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func delRoute(cidr, devName string) {
	_ = exec.Command("netsh", "interface", "ipv4", "delete", "route",
		"prefix="+cidr, "interface="+devName, "store=active").Run()
}

//go:build linux

package tun

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"strings"

	singtun "github.com/metacubex/sing-tun"
)

// checkPlatform 检查起 TUN 的前置条件：Linux 上要 root（/dev/net/tun 与 ip 命令都要求）。
func checkPlatform() error {
	if os.Geteuid() == 0 {
		return nil
	}
	return errors.New("Linux 上启用 TUN 需要 root 权限：请用 root 或给二进制加 CAP_NET_ADMIN 后启动")
}

// dnsMode：Linux 上 DNS 由本机 dnsx 监听提供，TUN 内不接管 53。
func dnsMode(autoRoute bool) string { return singtun.DNSModeDisabled }

// dnsServers：Linux 不往 TUN 里塞 DNS 服务器地址。
func dnsServers(gw netip.Addr) []netip.Addr { return nil }

// cleanupStale 删除指向 sing-tun 独立路由表的 ip rule，并清空该表。
// 只处理表号等于 DefaultIPRoute2TableIndex 的规则，不动其他进程的规则。
// name 在 Linux 上不参与判定（规则按表号识别），保留参数是为了和 Windows 版对齐。
func cleanupStale(name string, log *slog.Logger) {
	table := fmt.Sprint(singtun.DefaultIPRoute2TableIndex)
	out, err := exec.Command("ip", "rule", "show").Output()
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || !strings.Contains(line, "lookup "+table) {
				continue
			}
			fields := strings.Fields(line)
			prio := strings.TrimSuffix(fields[0], ":")
			if prio == "" {
				continue
			}
			if err := exec.Command("ip", "rule", "del", "priority", prio).Run(); err == nil {
				if log != nil {
					log.Info("清理残留 TUN 路由规则", "priority", prio, "table", table)
				}
			}
		}
	}
	_ = exec.Command("ip", "route", "flush", "table", table).Run()
}

// addRoute 让 fake-ip 网段走 TUN 设备（幂等）。
func addRoute(cidr, devName string) error {
	out, err := exec.Command("ip", "route", "replace", cidr, "dev", devName).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func delRoute(cidr, devName string) {
	_ = exec.Command("ip", "route", "del", cidr, "dev", devName).Run()
}

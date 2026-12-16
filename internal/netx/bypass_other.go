//go:build !linux && !windows

// 其余平台没有 TUN，直连不需要绕行。
package netx

import (
	"log/slog"
	"syscall"

	"github.com/FanchangWang/seno/internal/config"
)

// noopBypass 用于 Windows 等没有 TUN 的平台。
// 那里不存在"TUN 抢走默认路由"的问题，直连直接走系统路由即可。
type noopBypass struct{}

func newBypass(cfg config.TUN) Bypass { return noopBypass{} }

func (noopBypass) Name() string { return "noop" }

func (noopBypass) Control(network, address string, c syscall.RawConn) error { return nil }

func (noopBypass) Setup(log *slog.Logger) error {
	if log != nil {
		log.Info("当前平台无 TUN，直连拨号使用系统路由")
	}
	return nil
}

func (noopBypass) Teardown() {}

// ipv6Usable 在非 Linux 平台不做判断：Windows/macOS 上是否有 v6 出口
// 交给系统路由决定，连不通就是普通的连接失败。
func ipv6Usable() bool { return true }

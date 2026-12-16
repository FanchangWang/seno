//go:build !linux && !windows

// 其余平台（macOS 等）没有 TUN：按需求 7.4，配置里写 tun.enabled: true 时启动直接报错，
// 不静默降级成"只跑代理端口"。
package tun

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"runtime"

	"github.com/FanchangWang/seno/internal/config"
)

// DialFunc 与 Linux 版本保持一致，便于 app 层统一引用。
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// DNSFunc 保持签名一致。
type DNSFunc func(query []byte) ([]byte, bool)

// Options 在非 Linux 上只用于报错，字段与 Linux 版本一致。
type Options struct {
	Cfg        config.TUN
	FakeCIDR   string
	Dial       DialFunc
	DNS        DNSFunc
	Log        *slog.Logger
	EnableIPv6 bool
}

// Device 在非 Linux 上永远不会被创建。
type Device struct{}

// Supported 表示当前平台能不能真的起 TUN。
//
// 配置里的 tun.enabled 仍然按用户写的保留，由这一层决定做不做得到：
// 以后这个平台支持了 TUN，只改这里和 Start，配置和上层逻辑都不用动。
func Supported() bool { return false }

// Start 在当前平台直接返回错误（上层会先看 Supported，不会走到这里）。
func Start(ctx context.Context, opts Options) (*Device, error) {
	return nil, errors.New("当前平台（" + runtime.GOOS + "）没有 TUN 实现；Linux 和 Windows 支持")
}

// DroppedUDP 占位。
func (d *Device) DroppedUDP() int64 { return 0 }

// Stats 占位（非 Linux 不会启动 TUN）。
func (d *Device) Stats() (tcp, udp, dropped int64) { return 0, 0, 0 }

// Close 占位。
func (d *Device) Close() error { return nil }

// Package memguard 给长时间运行的进程加一道内存保险。
//
// 为什么需要它：小主机只有 1 GB 内存、往往还挂着 swap。任何一处常驻内存
// 增长（gvisor 协议栈缓冲、QUIC 收发队列、连接对象）在达到内核 OOM 线之前，
// 会先把整机拖进 swap 抖动——表现是负载 30+、SSH banner 超时、面板打不开，
// 而用户手上没有任何远程手段能把进程单独杀掉，只能拔电。
//
// 三档动作，越界才动手：
//   - 软阈值（默认 380MB）：调用 OnSoft（暂停周期探测），只在越界瞬间触发一次；
//   - 硬阈值（默认 480MB）：调用 OnHard，默认让进程自行退出，交给 systemd 拉起；
//   - 回落到软阈值以下：调用 OnResume，恢复正常节奏。
//
// 注意这里量的是 RSS（/proc/self/status 的 VmRSS），不是 Go 堆：
// gvisor、quic-go 的常驻缓冲都在堆内但被长期引用，GOMEMLIMIT 管不到它们，
// 反而会让 GC 空转。真正有效的是"按真实占用降级/重启"。
package memguard

import (
	"context"
	"log/slog"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Options 描述看门狗的阈值与回调。阈值为 0 表示关闭该档。
type Options struct {
	SoftMB   int64
	HardMB   int64
	Interval time.Duration
	Log      *slog.Logger
	OnSoft   func(rssMB int64)
	OnResume func()
	// OnHard 默认为"记一条错误日志后退出进程"；测试可以替换成收集信号。
	OnHard func(rssMB int64)
}

// Watch 阻塞运行直到 ctx 结束。
func Watch(ctx context.Context, o Options) {
	if o.Interval <= 0 {
		o.Interval = 15 * time.Second
	}
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	if o.SoftMB <= 0 && o.HardMB <= 0 {
		return
	}
	soft := false
	tk := time.NewTicker(o.Interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			mb, ok := RSSMB()
			if !ok {
				continue
			}
			if o.HardMB > 0 && mb >= o.HardMB {
				log.Error("内存超过硬阈值，主动退出交给 systemd 重启", "rss_mb", mb, "hard_mb", o.HardMB)
				if o.OnHard != nil {
					o.OnHard(mb)
				} else {
					os.Exit(1)
				}
				return
			}
			if o.SoftMB > 0 && mb >= o.SoftMB {
				if !soft {
					soft = true
					log.Warn("内存超过软阈值，暂停周期探测", "rss_mb", mb, "soft_mb", o.SoftMB)
					runtime.GC()
					if o.OnSoft != nil {
						o.OnSoft(mb)
					}
				}
			} else if soft && mb < o.SoftMB-40 {
				// 回落到软阈值下方留 40MB 迟滞，避免在临界点反复暂停/恢复。
				soft = false
				log.Info("内存回落，恢复周期探测", "rss_mb", mb)
				if o.OnResume != nil {
					o.OnResume()
				}
			}
		}
	}
}

// RSSMB 返回当前进程的常驻内存（MB）。Linux 读 /proc/self/status，
// 其他平台退化到 runtime.MemStats.Sys（含未归还给系统的虚拟内存，偏保守）。
func RSSMB() (int64, bool) {
	if kb, ok := procRSSKilobytes(); ok {
		return kb / 1024, true
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if ms.Sys == 0 {
		return 0, false
	}
	return int64(ms.Sys / (1 << 20)), true
}

func procRSSKilobytes() (int64, bool) {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, false
		}
		v, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return 0, false
		}
		return v, true
	}
	return 0, false
}

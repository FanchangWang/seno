package app

import (
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/FanchangWang/seno/internal/api"
	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/dnsx"
	"github.com/FanchangWang/seno/internal/fetchx"
	"github.com/FanchangWang/seno/internal/logx"
	"github.com/FanchangWang/seno/internal/probe"
	"github.com/FanchangWang/seno/internal/rule"
	senotun "github.com/FanchangWang/seno/internal/tun"
)

// restartFields 是"改了必须重启核心"的设置字段，与 apply 里的重启判断一一对应。
// 前端拿它给表单项打「需重启」标记；改这里必须同步改 apply，否则会出现
// "页面说立即生效、实际没生效"或反之。
var restartFields = []string{
	"listen.mixed",
	"dns.listen", "dns.fake_ip_range", "dns.enable_ipv6",
	"tun.enabled", "tun.name", "tun.address", "tun.address6", "tun.mtu",
	"tun.auto_route", "tun.direct_interface", "tun.direct_mark",
	"storage.path",
	"log.dir", "log.max_size_mb", "log.max_files", "log.console",
}

// RestartFields 返回需重启字段清单的副本。
func RestartFields() []string { return append([]string(nil), restartFields...) }

// hotState 负责"改完设置立刻生效"这部分。
//
// 原则：占了端口、建了设备、定了缓冲区大小的才需要重启；其余参数
// 一律就地替换（token、日志级别、DNS 上游、探测参数、保留天数、GitHub 镜像）。
// 用户讨厌的正是"改个超时也要重启"。
type hotState struct {
	mu      sync.Mutex
	applied config.Config // 上一次已生效的配置，用来算差异

	ruleOpts  rule.Options
	engine    *rule.Engine
	sched     *probe.Scheduler
	dns       *dnsx.Server
	api       *api.Server
	retention *atomic.Int64
	accessFn  func(bool) // 访问日志开关，可热改
	// web 是面板服务本身：面板端口改了只重启它，代理与 DNS 一概不动。
	web   *webService
	apiH  http.Handler
	bootH http.Handler
	log   *slog.Logger
}

// newHotState 记录启动配置作为基线。
func newHotState(cfg *config.Config) *hotState {
	return &hotState{applied: *cfg}
}

// apply 把新配置里能热更的部分应用掉，返回仍需重启的字段名。
func (h *hotState) apply(c *config.Config) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	old := h.applied
	h.applied = *c

	// ---- 立即生效 ----
	if h.api != nil {
		h.api.SetToken(c.Listen.APIToken)
	}
	logx.SetLevel(c.Log.Level)
	fetchx.SetDefault(c.Fetch.GitHubMirror)
	if h.retention != nil {
		h.retention.Store(int64(c.Storage.RetentionDays))
	}
	if h.dns != nil && (!sameList(old.DNS.Servers, c.DNS.Servers) || old.DNS.Timeout != c.DNS.Timeout) {
		h.dns.SetUpstream(c.DNS.Servers, c.DNS.Timeout.Std())
	}
	if h.engine != nil {
		opts := h.ruleOpts
		opts.DNSServers = c.DNS.Servers
		opts.DNSEnableIPv6 = c.DNS.EnableIPv6
		opts.ResolveTo = c.DNS.Timeout.Std()
		h.engine.SetOptions(opts)
	}
	if h.sched != nil {
		h.sched.SetOptions(c.Probe)
	}
	if h.accessFn != nil && old.Log.Access != c.Log.Access {
		h.accessFn(c.Log.Access)
	}

	// ---- 必须重启 ----
	var restart []string
	if old.Listen.Mixed != c.Listen.Mixed {
		restart = append(restart, "listen.mixed")
	}
	// 面板端口不靠整体重启：重启这个 Web UI 服务就行，代理连接一条都不会断。
	if old.Listen.API != c.Listen.API && h.web != nil {
		handler := h.apiH
		if handler == nil {
			handler = h.bootH
		}
		if err := h.web.start(c.Listen.API, handler); err != nil {
			// 新端口绑不上：留在原端口继续服务，并把这件事告诉用户。
			if h.log != nil {
				h.log.Warn("面板端口切换失败，仍在原端口服务", "addr", c.Listen.API, "err", err)
			}
			noteHost(hostNote{
				Level:  "warn",
				Title:  "面板端口 " + c.Listen.API + " 用不了，仍在原来的端口服务",
				Detail: "新端口绑不上（" + err.Error() + "）。请换一个端口，或先停掉占用它的程序。",
			})
		} else if h.api != nil {
			h.api.SetAPIListen(c.Listen.API)
		}
	}
	if old.DNS.Listen != c.DNS.Listen {
		restart = append(restart, "dns.listen")
	}
	if old.DNS.FakeIPRange != c.DNS.FakeIPRange {
		restart = append(restart, "dns.fake_ip_range")
	}
	if old.DNS.EnableIPv6 != c.DNS.EnableIPv6 {
		restart = append(restart, "dns.enable_ipv6")
	}
	// TUN 只在平台支持时才算"改了要重启"：不支持的平台上配置开关照留，
	// 运行状态永远是关，不该每次都提示用户去重启（重启也起不来）。
	if senotun.Supported() && (old.TUN.Enabled != c.TUN.Enabled || old.TUN.Name != c.TUN.Name ||
		old.TUN.Address != c.TUN.Address || old.TUN.Address6 != c.TUN.Address6 ||
		old.TUN.MTU != c.TUN.MTU || old.TUN.AutoRoute != c.TUN.AutoRoute ||
		old.TUN.DirectInterface != c.TUN.DirectInterface || old.TUN.DirectMark != c.TUN.DirectMark) {
		restart = append(restart, "tun")
	}
	if old.Storage.Path != c.Storage.Path {
		restart = append(restart, "storage.path")
	}
	// log.access 现在能热改，只有需要重建 logger/handler 的才重启。
	if old.Log.Dir != c.Log.Dir || old.Log.MaxSizeMB != c.Log.MaxSizeMB ||
		old.Log.MaxFiles != c.Log.MaxFiles || old.Log.Console != c.Log.Console {
		restart = append(restart, "log.dir")
	}
	return restart
}

func sameList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

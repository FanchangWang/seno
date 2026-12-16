package app

import (
	"log/slog"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/dnsx"
	"github.com/FanchangWang/seno/internal/netx"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/probe"
	"github.com/FanchangWang/seno/internal/rule"
	pruntime "github.com/FanchangWang/seno/internal/runtime"
	"github.com/FanchangWang/seno/internal/store"
)

// newProxyServer 单独成文件，方便后续阶段替换选路实现而不动 app.Run。
func newProxyServer(cfg *config.Config, p *pool.Pool, st *store.Store, dial *netx.Dialer, log *slog.Logger) (*pruntime.Server, *rule.Engine, *probe.Scheduler, *dnsx.Server, error) {
	engine, err := rule.New(rule.Options{
		RulesPath:     cfg.Path("rules/rules.yaml"),
		TargetsPath:   cfg.Path("rules/targets.yaml"),
		RuleSetsPath:  cfg.Path("rules/rulesets.yaml"),
		DataDir:       cfg.Data("data"),
		Log:           log,
		DNSServers:    cfg.DNS.Servers,
		DNSEnableIPv6: cfg.DNS.EnableIPv6,
		ResolveTo:     cfg.DNS.Timeout.Std(),
	})
	if err != nil {
		return nil, nil, nil, nil, err
	}
	// 直连拨号的域名解析也走配置里的 DNS，避免系统 DNS 的污染结果。
	dial.SetResolver(engine)

	sched := probe.NewScheduler(dial, p, st, cfg.Probe, engine.Targets, log)
	srv, err := pruntime.New(cfg, p, dial, log, engine, sched)
	if err != nil {
		engine.Close()
		return nil, nil, nil, nil, err
	}
	srv.SetAccessLog(cfg.Log.Access)

	// 探测让路与"够用即跳过"都靠运行时的真实信号：正在跑的流量、最近成功用过的路径。
	// 目的只有一个——别为了检测而检测，够用就别占带宽。
	sched.SetBusy(srv.Busy)
	sched.SetRecentlyUsed(srv.RecentlyUsed)

	fake, err := dnsx.NewFakeIP(cfg.DNS.FakeIPRange)
	if err != nil {
		engine.Close()
		return nil, nil, nil, nil, err
	}
	dnsSrv := dnsx.NewServer(fake, cfg.DNS.EnableIPv6, cfg.DNS.Listen, log)
	// 没有 TUN 就没有东西把 fake-ip 还原成域名，此时 DNS 服务必须返回真实结果。
	dnsSrv.SetRealMode(!cfg.TUN.Enabled)
	srv.SetFakeLookup(fake.Reverse)
	return srv, engine, sched, dnsSrv, nil
}

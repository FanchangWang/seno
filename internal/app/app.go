// Package app 负责把配置、日志、存储、节点池、拨号与代理服务装配起来。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/FanchangWang/seno/internal/api"
	"github.com/FanchangWang/seno/internal/assets"
	"github.com/FanchangWang/seno/internal/checks"
	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/memguard"
	"github.com/FanchangWang/seno/internal/netx"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/probe"
	"github.com/FanchangWang/seno/internal/rule"
	pruntime "github.com/FanchangWang/seno/internal/runtime"
	"github.com/FanchangWang/seno/internal/store"
	senotun "github.com/FanchangWang/seno/internal/tun"
	"github.com/FanchangWang/seno/internal/usage"
	"github.com/FanchangWang/seno/internal/version"
)

// Version 是当前发布版本，唯一的来源在 internal/version。
var Version = version.Version

// Options 是 serve 子命令的输入。命令行只有两项：配置目录与 Web UI 监听，
// 其余全部来自配置文件——这既是单文件分发的要求，也省掉"命令行和配置打架"的情况。
type Options struct {
	ConfigPath string
	// API 覆盖配置里的 Web UI 监听（命令行优先）。
	API string
	// StartDelay 在监听前等一段时间，给"重启核心"用：Windows 上父进程退出前不释放端口。
	// 命令行不再暴露，值来自环境变量 SENO_START_DELAY。
	StartDelay time.Duration
}

// tunNote 是启动进度里 DNS 行末尾的小尾巴：开了 TUN 就顺带说明它在接管流量。
func tunNote(on bool) string {
	if on {
		return "+ TUN"
	}
	return ""
}

// Run 启动主进程，阻塞到收到退出信号或服务返回错误。
func Run(ctx context.Context, opt Options) (retErr error) {
	// 重启核心时旧进程（Windows）退出前还占着端口：先等一下再绑，值来自 Restart。
	if d := startDelay(opt.StartDelay); d > 0 {
		time.Sleep(d)
	}
	boot.reset()
	// 启动失败必须让引导页读到原因：没这一层，页面只会显示"连不上"，
	// 用户还得回头翻终端。boot.fail 之后进度服务会多留几秒给它读。
	defer func() {
		if retErr != nil {
			boot.fail(retErr)
		}
	}()
	// 首次启动（配置还没写）时，面板要等用户填表，这段时间正好拿来下 geo。
	// 用的是内置加速源（含直连）——只在这一次用，写盘之后一律走用户配置。
	warm := startGeoWarm(ctx, opt.ConfigPath)

	// 面板是独立服务：引导、启动进度、正式 API 都挂在它上面，只换 handler 不换监听；
	// 引导里改了面板端口就重启这一个服务，跟代理、DNS 完全无关。
	ws := newWebService()
	defer ws.stop()

	// 没有配置文件时不报错，进入 Web 引导；写盘后继续正常启动。
	if _, err := os.Stat(opt.ConfigPath); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("检查配置: %w", err)
		}
		if err := RunSetup(ctx, opt.ConfigPath, ws, opt.API, func() map[string]any {
			if warm == nil {
				return nil
			}
			return warm.snapshot()
		}); err != nil {
			if errors.Is(err, ErrSetupCanceled) {
				return nil
			}
			return err
		}
		// 用户填表的时间不算启动耗时，从写盘那一刻重新计时。
		boot.reset()
		boot.set("config", "ok", "引导已写盘")
		// 引导写盘时已经逐字段校验过，这里不必再体检一遍——但结论仍然是"配置没问题"，
		// 所以记 ok（绿）而不是 skip：灰点看起来像没通过。
		boot.set("check", "ok", "引导写盘时已校验，这次不再重复体检")
	} else {
		boot.set("config", "run", "")
		boot.set("check", "run", "")
		// 已有配置，但 rules/ 或 sources/ 被删掉了：先补出厂模板再体检。
		// assets.Install 只写缺的文件，不会覆盖用户改过的那几份。
		if wrote, err := assets.Install(filepath.Dir(opt.ConfigPath)); err != nil {
			fmt.Fprintf(os.Stderr, "补出厂模板失败：%v\n", err)
		} else if len(wrote) > 0 {
			fmt.Fprintf(os.Stderr, "已补回缺失的出厂模板：%s\n", strings.Join(wrote, "、"))
		}
		// 已有配置：先体检，不通过就用上一版 .bak 自愈一次，仍不通过就不启动。
		// 带着坏配置起来只会表现为"规则莫名其妙不生效"，比直接报错难查得多。
		rep, healed := checkAndHeal(opt.ConfigPath)
		boot.set("config", "ok", opt.ConfigPath)
		checkState, checkDetail := "ok", ""
		if len(healed) > 0 {
			fmt.Fprintf(os.Stderr, "配置检查未通过，已回滚到上一版：%s\n", strings.Join(healed, "、"))
			checkState, checkDetail = "warn", "已回滚到上一版"
		}
		if !rep.OK {
			boot.set("check", "fail", rep.ErrLines())
			boot.fail(errors.New(rep.ErrLines()))
			return errors.New(rep.ErrLines())
		}
		for _, is := range rep.Issues {
			if is.Level == checks.LevelWarn {
				fmt.Fprintf(os.Stderr, "提醒：%s：%s\n", is.File, is.Detail)
			}
		}
		boot.set("check", checkState, checkDetail)
	}
	boot.set("runtime", "run", "")
	rt, cleanup, err := openRuntime(opt.ConfigPath)
	if err != nil {
		boot.set("runtime", "fail", err.Error())
		boot.fail(err)
		return err
	}
	defer cleanup()
	if n := rt.pool.Len(); n > 0 {
		boot.set("runtime", "ok", fmt.Sprintf("%d 个节点", n))
	} else {
		// 0 个节点写"0 个节点"等于什么都没说：空池是正常起始状态，
		// 要讲清楚"库开了、池子还空着"，以及下一步该去哪儿。
		boot.set("runtime", "ok", "数据库就绪 · 节点池为空（还没加来源）")
	}
	logger := rt.logger
	ws.log = logger

	// 命令行只覆盖 Web UI 监听：代理、DNS、token 一律以配置文件为准。
	if opt.API != "" {
		rt.cfg.Listen.API = opt.API
	}

	// 配置可能来自别的机器：TUN 这类跟机器绑死的项按当前平台落地。
	// 端口不做兜底——配置里写哪个就用哪个，绑不上直接启动失败：
	// 悄悄换端口只会让人以为在用的地址失效了都不知道为什么。
	resetHostNotes()
	adaptToHost(rt.cfg, logger)

	// TUN 场景必须有本机 DNS 服务：系统与局域网的 53 查询都需要一个可达的地址。
	//
	// Linux 上 TUN 不劫持 53，所以这里把 dnsx 挂到本机出口地址的 53 上，让系统与局域网都有地方问；
	// Windows 上 TUN 已经把适配器 DNS 指到网段内的 .2，整机解析天然走 dnsx，
	// 这一项只留回环给本机程序用（把它挂到局域网 53 上等于顺手开放了一个公开解析器）。
	if rt.cfg.TUN.Enabled && strings.TrimSpace(rt.cfg.DNS.Listen) == "" {
		if ip := outboundIPv4(); ip != "" && runtime.GOOS != "windows" {
			rt.cfg.DNS.Listen = net.JoinHostPort(ip, "53")
			logger.Info("TUN 模式未配置 dns.listen，使用本机出口地址监听", "addr", rt.cfg.DNS.Listen)
		} else {
			rt.cfg.DNS.Listen = "127.0.0.1:15353"
			logger.Info("TUN 模式未配置 dns.listen，DNS 只监听本机回环", "addr", rt.cfg.DNS.Listen)
		}
	}

	// 面板服务：引导阶段可能已经起来了（端口没换就只是换 handler，
	// 换过端口的话 setupHandler 已经把它重启到新地址了）。都走同一条路：绑定 + 挂进度页。
	if err := ws.start(rt.cfg.Listen.API, bootStatusHandler()); err != nil {
		boot.set("api", "fail", "面板端口起不来："+rt.cfg.Listen.API)
		return fmt.Errorf("面板端口 %s 起不来（换一个端口，或先停掉占用它的程序）: %w", rt.cfg.Listen.API, err)
	}
	// 启动失败时进度页多留 8 秒：页面还开着，700ms 问一次，得让它读到失败原因。
	defer func() {
		if retErr != nil && ws.running() {
			time.Sleep(8 * time.Second)
		}
	}()

	geoState, geoDetail := ensureGeo(ctx, rt.cfg.Data("data"), rt.cfg.Path("rules/rulesets.yaml"), rt.cfg.Path("rules/rules.yaml"), warm, logger,
		func(state, detail string) { boot.set("geo", state, detail) })
	boot.set("geo", geoState, geoDetail)

	bypass := netx.NewBypass(rt.cfg.TUN)
	if err := bypass.Setup(logger); err != nil {
		return fmt.Errorf("setup direct bypass: %w", err)
	}
	defer bypass.Teardown()
	dialer := netx.NewDialer(bypass, 10*time.Second)

	// 阶段三起，代理服务与 API 同进程启动。
	boot.set("proxy", "run", "")
	proxySrv, engine, sched, dnsSrv, err := newProxyServer(rt.cfg, rt.pool, rt.store, dialer, logger)
	if err != nil {
		boot.set("proxy", "fail", err.Error())
		boot.fail(err)
		return err
	}
	defer proxySrv.Close()
	defer engine.Close()
	// DNS 查询也必须走直连 mark，否则 TUN 起来后会把自己的解析也吞掉。
	engine.SetResolverDial(dialer.DialContext)
	if dnsSrv != nil {
		// AAAA 等真实解析走上游，同样要带直连 mark。
		dnsSrv.SetUpstream(rt.cfg.DNS.Servers, rt.cfg.DNS.Timeout.Std())
		dnsSrv.SetDial(dialer.DialContext)
	}

	// TUN 只在 Linux 构建里可用；启用时由它接管 TCP 与 UDP/53。
	var tunDev *senotun.Device
	if rt.cfg.TUN.Enabled {
		dev, err := senotun.Start(ctx, senotun.Options{
			Cfg:      rt.cfg.TUN,
			FakeCIDR: rt.cfg.DNS.FakeIPRange,
			Dial:     proxySrv.Dial,
			DNS: func(q []byte) ([]byte, bool) {
				if dnsSrv == nil {
					return nil, false
				}
				return dnsSrv.HandleQuery(q)
			},
			Log:        logger,
			EnableIPv6: rt.cfg.DNS.EnableIPv6,
		})
		if err != nil {
			// 起不来就当关闭继续：面板和代理端口都还能用，用户能在面板里看到原因。
			// 直接退出等于为一件"可选功能"把整个面板锁死。
			rt.cfg.TUN.Enabled = false
			logger.Warn("TUN 起不来，已按关闭继续启动", "err", err)
			noteHost(hostNote{
				Level:  "bad",
				Title:  "TUN 没起来，已按关闭继续运行",
				Detail: "启动 TUN 失败：" + err.Error() + "。代理端口仍然可用；要接管整机流量，请修好权限/配置后重启。",
			})
			boot.set("dns", "warn", "TUN 没起来，已关闭")
		} else {
			tunDev = dev
			defer tunDev.Close()
		}
	}

	logger.Info("seno 启动",
		"version", Version,
		"config", opt.ConfigPath,
		"mixed", rt.cfg.Listen.Mixed,
		"api", rt.cfg.Listen.API,
		"bypass", bypass.Name(),
		"tun", rt.cfg.TUN.Enabled,
		"nodes", rt.pool.Len(),
		"go", goVersion(),
	)

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := rt.store.AddEvent(ctx, "info", "start", "进程启动 version="+Version); err != nil {
		logger.Warn("写启动事件失败", "err", err)
	}
	defer func() {
		_ = rt.store.AddEvent(context.Background(), "info", "stop", "进程退出")
	}()

	var retention atomic.Int64
	retention.Store(int64(rt.cfg.Storage.RetentionDays))
	go pruneLoop(ctx, rt.store, func() int { return int(retention.Load()) }, logger)

	// 热更新：保存设置/规则后立刻生效，只有监听、TUN 这类必须重建的东西才提示重启。
	// 节点来源（订阅源）管理器：Web UI 的来源页与手动刷新都走它。
	//
	// 直连拨号器单独造一个、不带项目 DNS：dialer 上的解析器是给代理出站做 fake-ip
	// 反查用的，拿它去连"直连"的订阅地址会连到假 IP。这里只要 bypass 的绕行标记，
	// 域名交给系统 DNS。
	srcDirect := netx.NewDialer(bypass, 30*time.Second)
	srcMgr := newSourceManager(rt.cfg.Path("sources/sources.yaml"), rt.cfg.Data("tmp"), rt.pool, logger, srcDirect.DialContext)
	// 池里的节点是上一轮进程留下的，来源状态却是空的：先按节点归属把数量补上，
	// 否则重启后到首轮拉取之间，页面会把"还没拉"显示成"失败 / 0 个节点"。
	srcMgr.seed()

	// 节点池有了新节点，存活结论就旧了：顺手把 204 那一轮提到队列前面。
	// 不加这一下，新节点最长要等一个完整周期（10 分钟）才会出现在节点列表里。
	srcMgr.SetOnNodesAdded(func(n int) {
		logger.Info("来源拉到新节点，安排一次存活探测", "节点", n)
		proxySrv.NudgeDefault()
	})

	// 探测把路径剔除时，挂在这些路径上的域名绑定要跟着松开：
	// 否则域名会一直往一条已经不通过的线上打，直到 30 分钟绑定期满。
	sched.SetOnDrop(func(target string, nodeIDs []string) {
		if target == "" {
			for _, id := range nodeIDs {
				if n := proxySrv.DropNode(id); n > 0 {
					logger.Info("路径被判死，释放域名绑定", "node", id, "bindings", n)
				}
			}
			return
		}
		if n := proxySrv.DropTargetNodes(target, nodeIDs); n > 0 {
			logger.Info("目标剔除路径，释放域名绑定", "target", target, "paths", len(nodeIDs), "bindings", n)
		}
	})

	hot := newHotState(rt.cfg)
	hot.engine, hot.sched, hot.dns = engine, sched, dnsSrv
	hot.retention = &retention
	hot.accessFn = proxySrv.SetAccessLog
	// 面板端口热切换只需要动这一个服务，把句柄交给 hot。
	hot.web, hot.bootH, hot.log = ws, bootStatusHandler(), logger
	hot.ruleOpts = rule.Options{
		RulesPath:     rt.cfg.Path("rules/rules.yaml"),
		TargetsPath:   rt.cfg.Path("rules/targets.yaml"),
		RuleSetsPath:  rt.cfg.Path("rules/rulesets.yaml"),
		DataDir:       rt.cfg.Data("data"),
		Log:           logger,
		DNSServers:    rt.cfg.DNS.Servers,
		DNSEnableIPv6: rt.cfg.DNS.EnableIPv6,
		ResolveTo:     rt.cfg.DNS.Timeout.Std(),
	}

	deps := api.Deps{
		Store:     rt.store,
		Token:     rt.cfg.Listen.APIToken,
		Version:   Version,
		StartedAt: time.Now(),
		Bypass:    bypass.Name(),
		Listen:    rt.cfg.Listen.Mixed,
		APIListen: rt.cfg.Listen.API,
		TUNOn:     rt.cfg.TUN.Enabled,
		Pool:      rt.pool,
		Prober:    sched,
		Engine:    engine,
		Warming:   proxySrv.WarmingUp,
		Routes:    proxySrv.RouteHits,

		Connections:  proxySrv.Connections,
		CloseConn:    proxySrv.CloseConn,
		Traffic:      proxySrv.Traffic,
		Bindings:     proxySrv.Bindings,
		Unbind:       proxySrv.Unbind,
		DropNode:     proxySrv.DropNode,
		ConfigPath:   opt.ConfigPath,
		Cfg:          rt.cfg,
		RulesPath:    rt.cfg.Path("rules/rules.yaml"),
		TargetsPath:  rt.cfg.Path("rules/targets.yaml"),
		RuleSetsPath: rt.cfg.Path("rules/rulesets.yaml"),
		LogFile:      filepath.Join(rt.cfg.Data(rt.cfg.Log.Dir), "seno.log"),
		DataDir:      rt.cfg.Data("data"),
		Restart:      Restart,
		// 规则/目标/规则集保存后立刻换快照；探测侧由 Reconcile 自己比对签名：
		// 新增目标起循环、改过配置的目标重探、其它目标保持原节奏。
		// 以前这里无条件 TriggerAll，改一个目标会把所有目标一起翻一遍。
		ReloadRules: func() error {
			if err := engine.Reload(); err != nil {
				return err
			}
			sched.Reconcile()
			return nil
		},
		HotApply:      func(c *config.Config) []string { return hot.apply(c) },
		RestartFields: RestartFields(),
		Sources:       srcMgr.List,
		RefreshSource: srcMgr.Refresh,
		SaveSource:    srcMgr.SaveSource,
		DeleteSource:  srcMgr.DeleteSource,
		ManualNodes:   srcMgr.ManualText,
		SaveManual:    srcMgr.SaveManual,
		// 页面横幅：全部从内存里的现有状态算，不额外探测、不落库。
		// 启动期被适配过的事（端口换过、TUN 被关掉）排在最前面，用户一进来就知道。
		Alerts: func() []api.Alert {
			out := make([]api.Alert, 0, 4)
			for _, n := range hostNoteList() {
				out = append(out, api.Alert{Level: n.Level, Title: n.Title, Detail: n.Detail})
			}
			return append(out, buildAlerts(rt.pool, sched, srcMgr.List, sched.Paused(),
				!boot.snapshot().Ready || proxySrv.WarmingUp())...)
		},
		// 启动进度：引导页换端口跳过来之后，靠它显示"起没起来、卡在哪一步"。
		Boot: func() any { return boot.snapshot() },
	}
	if dnsSrv != nil {
		deps.DNSListen = rt.cfg.DNS.Listen
		deps.DNSFakeIPs = func() int { return dnsSrv.FakeIP().Len() }
	}
	if tunDev != nil {
		deps.TUNStats = func() (int64, int64, int64) { return tunDev.Stats() }
	}
	apiSrv := api.New(deps)
	hot.api = apiSrv
	hot.apiH = apiSrv.Handler()
	if rt.cfg.Listen.APIToken == "" && !config.IsLoopbackListen(rt.cfg.Listen.API) {
		logger.Warn("面板已对内网开放且没有设置 API Token，同一网络的设备都能打开并修改配置",
			"api", rt.cfg.Listen.API)
	}

	errCh := make(chan error, 2)
	// 换 handler 而不是重新监听：面板端口全程不中断，页面不会在切正式 API 时掉连。
	ws.setHandler(apiSrv.Handler())
	go func() { errCh <- proxySrv.Serve(ctx) }()
	// 两个监听各自真实探活："goroutine 起来了"不等于"端口通了"，
	// 端口被占时 Serve 会立刻返回，这里必须如实标失败。
	go func() {
		if waitListen(ctx, rt.cfg.Listen.Mixed, 15*time.Second) {
			boot.set("proxy", "ok", rt.cfg.Listen.Mixed)
			return
		}
		boot.set("proxy", "fail", "端口没起来："+rt.cfg.Listen.Mixed)
	}()
	// 面板在 ws.start 成功时就已经通了，这里只把状态记下来。
	go func() {
		if waitListen(ctx, rt.cfg.Listen.API, 20*time.Second) {
			boot.set("api", "ok", ws.Addr())
			return
		}
		boot.set("api", "fail", "端口没起来："+rt.cfg.Listen.API)
		boot.fail(errors.New("面板端口没起来：" + rt.cfg.Listen.API))
	}()
	// 探测结论持久化在 SQLite 里，重启后先恢复上一轮，避免所有路径都"没有结论"。
	if n, err := sched.Restore(ctx); err != nil {
		logger.Warn("恢复探测结论失败，启动后将重新探测", "err", err)
	} else if n > 0 {
		logger.Info("已恢复上次的探测结论", "paths", n)
	}
	// 预热要抢先入队：它就是存活层的首轮，排在所有周期任务之前，别被后面的任务插队。
	warmDone := proxySrv.StartWarmup()
	// 订阅源按各自的 interval 挂成周期任务，优先级低于存活层、高于业务目标：
	// 节点池的输入得先到，后面的探测才有东西可测。
	srcMgr.Attach(sched.Queue())
	go sched.Start(ctx)
	// 流量日聚合：连接结束时把字节数累加进内存，30 秒批量落盘。
	// 只统计真实代理流量（0 字节的握手失败不计），直连归到 direct。
	useAgg := usage.New(rt.store)
	proxySrv.SetUsageSink(func(c pruntime.ConnInfo) {
		useAgg.AddConn(c.Start, c.Host, c.Node, c.Target, c.Up, c.Down)
	})
	go useAgg.Run(ctx)
	// 内存看门狗：阈值由 systemd unit 通过环境变量注入，没设就完全不介入。
	// 软阈值只暂停周期探测（手动重探仍可用），硬阈值让进程自己退出交给 systemd 拉起——
	// 这样 1GB 的机器不会再被拖进 swap 抖动、连 SSH 都进不去。
	if softMB, hardMB := memEnvMB("SENO_MEM_SOFT_MB"), memEnvMB("SENO_MEM_HARD_MB"); softMB > 0 || hardMB > 0 {
		go memguard.Watch(ctx, memguard.Options{
			SoftMB:   softMB,
			HardMB:   hardMB,
			Log:      logger,
			OnSoft:   func(int64) { sched.Pause() },
			OnResume: func() { sched.Resume() },
			OnHard: func(mb int64) {
				// 先落一条事件再退出：重启后能在面板的事件里看到"是被内存保护干掉的"。
				_ = rt.store.AddEvent(context.Background(), "error", "oom-guard",
					"内存超过硬阈值 "+strconv.FormatInt(mb, 10)+"MB，进程主动退出")
				os.Exit(1)
			},
		})
	}
	// 预热任务已经入队，这里等它跑完并打日志（期间代理请求返回 NO_PROBE_DATA）；
	// 同时把"节点池真的有东西可用"作为最后一道门槛——面板能打开却一条节点都没有，
	// 进去也只能看着空列表，不如把这一步做完再放用户进去。
	go waitNodePool(ctx, rt.pool, srcMgr, sched, proxySrv, warmDone, logger)
	if dnsSrv != nil {
		go func() {
			if err := dnsSrv.Serve(ctx); err != nil {
				logger.Error("DNS 服务退出", "err", err)
			}
		}()
		if strings.TrimSpace(rt.cfg.DNS.Listen) == "" {
			boot.set("dns", "skip", "未启用（没配监听地址）")
		} else {
			boot.set("dns", "ok", rt.cfg.DNS.Listen+tunNote(rt.cfg.TUN.Enabled))
		}
	} else if rt.cfg.TUN.Enabled {
		boot.set("dns", "ok", "TUN 已启动")
	} else {
		boot.set("dns", "skip", "未启用（TUN 和 DNS 都没开）")
	}

	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		return err
	}
}

// waitNodePool 等节点池真的有结论，再让启动进度收尾。
//
// 为什么不"面板一通就放行"：探测没跑完时面板里的节点可用性、选路、目标页全是空的，
// 进去了也什么都干不了。所以这里按真实状态等，但同时把在等什么、等到哪一步实时写到
// 进度行上（拉来源 1/3、探测 9/16 可用 4），让人看得懂，而不是只看见秒数在跳。
//
// 只有三种情况会提前放行，因为再等也没用：一条来源都没配（要进面板去加）、来源都
// 跑完了还是一节点没有（订阅本身是空的/挂了）、到了硬上限（默认 10 分钟，日志留痕）。
func waitNodePool(ctx context.Context, p *pool.Pool, srcMgr *sourceManager, sched *probe.Scheduler,
	proxy *pruntime.Server, warmDone <-chan struct{}, log *slog.Logger) {
	boot.set("pool", "run", "首轮探测")
	// 预热就是"跑第一轮探测"。它返回即代表第一轮有结论了（或 90 秒兜底），
	// 用它当放行条件，而不是盯着进度里的 Running 起落——探测是周期任务，
	// 第一轮结束后会立刻开下一轮，Running 只会短暂为 false，很容易永远等不到。
	probed := make(chan struct{})
	go func() {
		defer close(probed)
		proxy.Warmup(ctx, warmDone)
	}()

	const limit = 10 * time.Minute
	deadline := time.Now().Add(limit)
	var last string
	round := 0
	var lastStarted time.Time
	for {
		nodes := p.Len()
		srcTotal, srcDone := countSources(srcMgr)
		pr, hasTarget := probeDefault(sched)
		// 探测是周期性的，Done/Total 每轮从零开始。轮次变了就在文案里写明"第 N 轮"，
		// 否则用户会看到 10/16 突然回到 3/16，以为进度倒退了。
		if pr.Started != lastStarted {
			lastStarted = pr.Started
			round++
		}
		paths, usable, _, _ := schedStats(sched)

		firstDone := false
		select {
		case <-probed:
			firstDone = true
		default:
		}

		detail := ""
		switch {
		case srcTotal > 0 && srcDone < srcTotal:
			detail = fmt.Sprintf("拉取来源 %d/%d", srcDone, srcTotal)
			if nodes > 0 {
				detail += fmt.Sprintf(" · 已有 %d 个节点", nodes)
			}
		case pr.Running && pr.Total > 0:
			detail = fmt.Sprintf("第 %d 轮探测 %d/%d · 可用 %d", round, pr.Done, pr.Total, pr.Pass)
		case paths > 0:
			detail = fmt.Sprintf("路径 %d · 可用 %d", paths, usable)
		case nodes > 0:
			detail = fmt.Sprintf("节点 %d，等第一轮探测", nodes)
		}
		if detail != "" && detail != last {
			boot.set("pool", "run", detail)
			last = detail
		}

		switch {
		case srcDone == srcTotal && nodes > 0 && (!hasTarget || firstDone):
			boot.set("pool", "ok", fmt.Sprintf("%d 个节点 · 可用 %d", nodes, usable))
			boot.finish("")
			return
		case srcDone == srcTotal && nodes == 0:
			// 来源都跑过一遍还是一条没有（或者压根没配来源）：再等也不会自己出现。
			boot.set("pool", "warn", "还没有节点，进面板添加来源")
			boot.finish("")
			return
		case time.Now().After(deadline):
			log.Warn("等节点池超时，先进面板", "nodes", nodes, "probe_done", pr.Done, "probe_total", pr.Total)
			boot.set("pool", "warn", fmt.Sprintf("等探测超时（%d/%d），先进面板", pr.Done, pr.Total))
			boot.finish("")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// countSources 返回启用的来源数与已经跑过一轮的数量（引导期用来显示"拉取来源 1/3"）。
func countSources(m *sourceManager) (total, done int) {
	if m == nil {
		return 0, 0
	}
	for _, s := range m.List() {
		if !s.Enabled {
			continue
		}
		total++
		if s.LastRun != nil {
			done++
		}
	}
	return total, done
}

// probeDefault 取 default 目标的当前轮进度。hasTarget=false 表示规则里没有
// default 目标（比如规则被清空），那就没什么可等的。
func probeDefault(s *probe.Scheduler) (probe.Progress, bool) {
	if s == nil {
		return probe.Progress{}, false
	}
	for _, p := range s.Progress() {
		if p.Target == rule.DefaultTarget {
			return p, true
		}
	}
	return probe.Progress{}, false
}

// schedStats 取"上一轮落库的结论"：路径条数与可用条数，不会随新一轮开始而清零。
func schedStats(s *probe.Scheduler) (paths, usable int, last time.Time, errMsg string) {
	if s == nil {
		return 0, 0, time.Time{}, ""
	}
	return s.Stats(rule.DefaultTarget)
}

// startDelay 取启动前等待：优先用调用方传的，否则读 Restart 给子进程设的环境变量。
func startDelay(d time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	if v, err := time.ParseDuration(strings.TrimSpace(os.Getenv("SENO_START_DELAY"))); err == nil && v > 0 {
		return v
	}
	return 0
}

// memEnvMB 读取以 MB 为单位的环境变量；非法或未设置返回 0（表示不启用该档）。
func memEnvMB(key string) int64 {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return 0
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func pruneLoop(ctx context.Context, db *store.Store, days func() int, log *slog.Logger) {
	run := func() {
		p, e, err := db.Prune(ctx, days())
		if err != nil {
			log.Warn("清理过期数据失败", "err", err)
			return
		}
		if p+e > 0 {
			log.Info("清理过期数据", "probe_results", p, "events", e)
		}
	}
	// 先清一次再等 ticker：长期运行的库重启后不该还要再等 6 小时才清理。
	run()
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

func goVersion() string {
	return runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH
}

// outboundIPv4 探测本机默认出口的 IPv4 地址（不产生真实流量）。
func outboundIPv4() string {
	c, err := net.Dial("udp", "223.5.5.5:80")
	if err != nil {
		return ""
	}
	defer c.Close()
	if ua, ok := c.LocalAddr().(*net.UDPAddr); ok && ua.IP != nil {
		return ua.IP.String()
	}
	return ""
}

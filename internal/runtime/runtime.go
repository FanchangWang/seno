// Package runtime 负责把入站、出站、节点池、规则与探测结论装配成可用的代理服务。
//
// 选路原则（需求 6.5）：规则解析出目标 T 与档位 F，候选只取 T 上 PASS 的路径；
// 没有候选就明确失败，不跨目标借集合、不盲选、不静默直连。
package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/inbound"
	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	"github.com/FanchangWang/seno/internal/outbound"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/probe"
	"github.com/FanchangWang/seno/internal/rule"
)

// 选路失败原因码，与 6.5 一致。
const (
	ErrNoCandidate = "NO_CANDIDATE"
	ErrNoProbeData = "NO_PROBE_DATA"
)

// RouteError 携带原因码，便于上层与日志区分"没有可用路径"和"还没探测"。
type RouteError struct {
	Code   string
	Target string
	Detail string
}

func (e *RouteError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Code, e.Target, e.Detail)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Target)
}

type breaker struct {
	fails    int
	openedAt time.Time
	until    time.Time
}

type Server struct {
	pool   *pool.Pool
	dial   *netx.Dialer
	log    *slog.Logger
	cfgPs  atomic.Pointer[config.Runtime]
	probeC config.Probe
	in     *inbound.Mixed
	engine *rule.Engine
	prober *probe.Scheduler

	mu    sync.Mutex
	brk   map[string]*breaker
	cache map[string]cachedOutbound
	// kickAt 记录每个目标最近一次程序自发 Kick 探测的时间，用于节流，
	// 避免熔断期间每个失败请求都把探测队列提前。
	kickAt map[string]time.Time
	// sticky 是"注册域 → 节点"的粘性绑定（阶段六）。
	// 同一站点的多个域名各占一个节点，站点整体就能用上好几条线路；
	// 同一个域名则始终落在同一条线上，不会因为一次选路抖动就换出口。
	sticky map[string]stickyEntry
	// usedAt 记录每条路径最近一次"成功建立连接"的时间。
	// 探测调度用它判断这条线是不是一直在用：一直在用就不必再测一遍。
	usedAt map[string]time.Time

	// routes 保存最近的真实连接选路，供 `seno route` 与 /api/routes 查询。
	routes *routeLog
	// conns 保存活跃连接与最近关闭的连接，供 Web UI 的"连接"页使用。
	conns *connTrack
	// access 为 true 时每条连接都打一行 info 访问日志（log.access）。
	access atomic.Bool

	// fakeLookup 把 fake-ip 还原成域名；未启用 fake-ip 时为 nil。
	fakeLookup func(netip.Addr) (string, bool)

	warming atomic.Bool
}

// cachedOutbound 记录出站与它对应的节点指针：节点被重新导入（新指针）时按新配置重建。
type cachedOutbound struct {
	o    outbound.Outbound
	node *model.Node
	at   time.Time
}

// usable 判断缓存里的出站还能不能复用：节点对象变了（配置重载）就必须重建。
func (ce cachedOutbound) usable(n *model.Node) bool {
	return ce.o != nil && ce.node == n
}

// SetFakeLookup 注入 fake-ip 反查函数（TUN 模式使用）。
func (s *Server) SetFakeLookup(fn func(netip.Addr) (string, bool)) { s.fakeLookup = fn }

// New 装配代理服务。engine 与 prober 由 app 层构造，二者都必须非 nil。
func New(cfg *config.Config, p *pool.Pool, dial *netx.Dialer, log *slog.Logger, engine *rule.Engine, prober *probe.Scheduler) (*Server, error) {
	if engine == nil || prober == nil {
		return nil, errors.New("规则引擎与探测器必须初始化")
	}
	s := &Server{
		pool: p, dial: dial, log: log, probeC: cfg.Probe,
		engine: engine, prober: prober,
		brk: map[string]*breaker{}, cache: map[string]cachedOutbound{},
		kickAt: map[string]time.Time{},
		sticky: map[string]stickyEntry{},
		usedAt: map[string]time.Time{},
		routes: newRouteLog(),
		conns:  newConnTrack(),
	}
	in, err := inbound.NewMixed(cfg.Listen.Mixed, s.Dial, log)
	if err != nil {
		return nil, err
	}
	s.in = in
	s.SetRuntimeOptions(cfg.Runtime)
	return s, nil
}

func (s *Server) Addr() string { return s.in.Addr() }

// SetAccessLog 控制是否逐条输出访问日志（config.log.access）。
func (s *Server) SetAccessLog(on bool) { s.access.Store(on) }

// SetRuntimeOptions 热更新重试与熔断参数（设置页保存后立即生效，不用重启）。
func (s *Server) SetRuntimeOptions(rt config.Runtime) { s.cfgPs.Store(&rt) }

func (s *Server) rtOpts() *config.Runtime {
	if p := s.cfgPs.Load(); p != nil {
		return p
	}
	return &config.Runtime{}
}

// WarmingUp 表示启动预热还没结束。
func (s *Server) WarmingUp() bool { return s.warming.Load() }

// DialNode 用指定节点拨号（不经过规则与选路），供内部探测与排障使用。
func (s *Server) DialNode(ctx context.Context, nodeID, network, addr string) (net.Conn, error) {
	var target *model.Node
	for _, n := range s.pool.Active() {
		if n.ID == nodeID {
			target = n
			break
		}
	}
	if target == nil {
		return nil, fmt.Errorf("节点 %s 不存在或未启用", nodeID)
	}
	o, err := s.outboundFor(target)
	if err != nil {
		return nil, err
	}
	c, err := o.DialContext(ctx, network, addr)
	if err != nil {
		s.recordFailure(nodeID)
		return nil, err
	}
	s.recordSuccess(nodeID)
	return c, nil
}

// Serve 阻塞直到 ctx 取消。
func (s *Server) Serve(ctx context.Context) error {
	s.log.Info("mixed 入站已监听", "addr", s.in.Addr(), "rules", s.engine.RuleCount())
	s.startConnSampler(ctx)
	go s.sweepLoop(ctx)
	return s.in.Serve(ctx)
}

// sweepEvery 是"回收不存在的节点"的间隔。订阅源每隔几小时换一批节点，
// 缓存与熔断表如果只增不减，跑几天就是几百个用不到的出站对象。
const sweepEvery = 10 * time.Minute

func (s *Server) sweepLoop(ctx context.Context) {
	tk := time.NewTicker(sweepEvery)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			s.sweep()
		}
	}
}

// sweep 关掉已经不在节点池里的出站，并清掉对应的熔断与"最近使用"记录。
//
// 为什么要主动关：mieru / hysteria2 这类出站自带后台运行时（goroutine + 收发缓冲），
// 节点被订阅源删掉后没人再引用它，不 Close 就一直挂在内存里。
func (s *Server) sweep() {
	if s.pool == nil {
		return
	}
	alive := make(map[string]struct{}, s.pool.Len())
	for _, n := range s.pool.List() {
		alive[n.ID] = struct{}{}
	}
	var dead []outbound.Outbound
	s.mu.Lock()
	for id, ce := range s.cache {
		if _, ok := alive[id]; ok {
			continue
		}
		dead = append(dead, ce.o)
		delete(s.cache, id)
	}
	for id := range s.brk {
		if _, ok := alive[id]; !ok {
			delete(s.brk, id)
		}
	}
	// 最近使用记录只对"还在池里"的节点有意义，留着也只会让口径失真。
	for id := range s.usedAt {
		if _, ok := alive[id]; !ok {
			delete(s.usedAt, id)
		}
	}
	s.mu.Unlock()
	for _, o := range dead {
		if o != nil {
			o.Close()
		}
	}
	if len(dead) > 0 {
		s.log.Info("回收已不存在的节点的出站", "count", len(dead))
	}
}

// StartWarmup 让存活层的第一轮立刻跑，返回完成信号。
//
// 预热就是 default 自己的首轮周期任务，不是另起的一条一次性任务：
// 分成两条时，周期任务的到期时间在注册那一刻就算死了，预热跑完不会重排它，
// 启动几分钟后会再整轮跑一遍。必须在注册其它周期任务之前调用，先入队才排最前。
func (s *Server) StartWarmup() <-chan struct{} {
	if s.engine.Targets()[rule.DefaultTarget] == nil {
		return nil
	}
	s.warming.Store(true)
	return s.prober.StartWarm(rule.DefaultTarget)
}

// NudgeDefault 把存活层（default）的下一轮提前到"现在"，但仍按排队规则让路。
// 用在"节点池刚进了新节点"这种场合：没有 204 结论的节点不可用，不能等一个完整周期。
func (s *Server) NudgeDefault() {
	if s.engine.Targets()[rule.DefaultTarget] == nil {
		return
	}
	s.prober.Nudge(rule.DefaultTarget)
}

// Warmup 等预热那一轮跑完（最多 90 秒），期间端口正常监听，
// 但需要代理的连接返回 NO_PROBE_DATA（需求 6.5.1）。
func (s *Server) Warmup(ctx context.Context, done <-chan struct{}) {
	t := s.engine.Targets()[rule.DefaultTarget]
	if t == nil || done == nil {
		return
	}
	defer s.warming.Store(false)
	start := time.Now()

	// 4 核小主机上 default 全量（19~30 条路径）实测 50~60 秒，60 秒卡在临界线上，
	// 每次启动都刷一条"预热超时"。给到 90 秒，正常一轮能跑完再放开代理请求。
	wctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	select {
	case <-done:
		total, pass, _, _ := s.prober.Stats(t.Name)
		s.log.Info("预热完成", "target", t.Name, "paths", total, "pass", pass,
			"cost", time.Since(start).String())
	case <-wctx.Done():
		total, pass, _, _ := s.prober.Stats(t.Name)
		s.log.Warn("预热超时，仍未有可靠结论；期间代理请求返回 NO_PROBE_DATA",
			"target", t.Name, "paths", total, "pass", pass)
	}
}

func (s *Server) Close() error {
	if s.conns != nil {
		s.conns.closeAll()
	}
	s.mu.Lock()
	for _, ce := range s.cache {
		ce.o.Close()
	}
	s.cache = map[string]cachedOutbound{}
	s.mu.Unlock()
	return s.in.Close()
}

// Dial 是入站回调：先过规则，再按目标与档位选路。
func (s *Server) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	start := time.Now()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	// fake-ip 反查：TUN 下客户端连的是假地址，这里还原成域名再走规则与出站（需求 7.2）。
	if ip, e := netip.ParseAddr(host); e == nil && s.fakeLookup != nil {
		if d, ok := s.fakeLookup(ip); ok {
			host = d
			if port != "" {
				addr = net.JoinHostPort(d, port)
			} else {
				addr = d
			}
		}
	}
	d, err := s.engine.Decision(ctx, host, netip.Addr{})
	if err != nil {
		s.accessLog(host, nil, "", err, start)
		return nil, err
	}
	if d.Direct {
		s.log.Debug("规则直连", "host", host, "rule", d.Rule)
		s.hit(RouteHit{Host: host, Rule: d.Rule, Action: "direct", Node: "direct", OK: true})
		c, derr := s.dial.DialContext(ctx, network, addr)
		s.accessLog(host, d, "direct", derr, start)
		if derr != nil {
			return nil, derr
		}
		return s.track(c, host, d.Rule, "", "direct"), nil
	}

	cands := s.stickyOrder(host, s.candidates(d.Target), d.Target)
	if len(cands) == 0 {
		// 节点池完全是空的（新装、还没加订阅）：这时按直连放行。
		// 池里有节点但都没通过探测是另一回事——那种情况必须如实失败，
		// 否则用户会以为"代理生效了"，实际全都在裸奔。
		if s.pool == nil || len(s.pool.List()) == 0 {
			s.log.Debug("节点池为空，按直连放行", "host", host, "rule", d.Rule)
			s.hit(RouteHit{Host: host, Rule: d.Rule, Action: "direct", Node: "direct", Err: "EMPTY_POOL"})
			c, derr := s.dial.DialContext(ctx, network, addr)
			s.accessLog(host, d, "direct", derr, start)
			if derr != nil {
				return nil, derr
			}
			return s.track(c, host, d.Rule, "", "direct"), nil
		}
		if !s.prober.HasData(d.Target) {
			s.hit(RouteHit{Host: host, Rule: d.Rule, Action: d.Action, Target: d.Target, Err: ErrNoProbeData})
			err := &RouteError{Code: ErrNoProbeData, Target: d.Target, Detail: "目标尚无探测结论"}
			s.accessLog(host, d, "", err, start)
			return nil, err
		}
		s.hit(RouteHit{Host: host, Rule: d.Rule, Action: d.Action, Target: d.Target, Err: ErrNoCandidate})
		err := &RouteError{Code: ErrNoCandidate, Target: d.Target, Detail: "目标 " + d.Target + " 下没有通过探测的路径"}
		s.accessLog(host, d, "", err, start)
		return nil, err
	}

	var lastErr error
	attempted := 0
	for _, n := range cands {
		// dial_retry 只限制真的发起过连接的次数；
		// 协议尚未实现属于本地能力缺失，不该消耗重试预算。
		if attempted > s.rtOpts().DialRetry {
			break
		}
		o, err := s.outboundFor(n)
		if err != nil {
			lastErr = err
			continue
		}
		attempted++
		c, err := o.DialContext(ctx, network, addr)
		if err != nil && ctx.Err() == nil {
			// 缓存的长连接出站可能已被对端或中间网络回收（如 hy2 的 QUIC
			// 空闲超时），这种对象不会自愈：淘汰后当场重建再试一次，
			// 免得用户的第一个请求直接失败、还要等下一次重试。
			// 客户端自己取消的请求不算线路故障，不能顺手淘汰健康缓存。
			s.evictOutbound(n.ID)
			if o2, e2 := s.outboundFor(n); e2 == nil {
				c, err = o2.DialContext(ctx, network, addr)
			}
		}
		if err == nil {
			s.recordSuccess(n.ID)
			s.hit(RouteHit{
				Host: host, Rule: d.Rule, Action: d.Action,
				Target: d.Target,
				Node:   n.ID, OK: true,
			})
			s.accessLog(host, d, n.ID, nil, start)
			return s.track(c, host, d.Rule, d.Target, n.ID), nil
		}
		lastErr = err
		s.recordFailure(n.ID)
		s.log.Debug("节点连接失败", "node", n.ID, "protocol", n.Protocol, "err", err)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("全部候选失败")
	}
	s.hit(RouteHit{
		Host: host, Rule: d.Rule, Action: d.Action,
		Target: d.Target, Err: "ALL_FAILED: " + lastErr.Error(),
	})
	s.accessLog(host, d, "", lastErr, start)
	return nil, lastErr
}

// candidates 按探测结论给出业务目标可用的候选节点（需求 6.5 / 9.5）。
//
// 候选只有一个来源：节点探测器的 ordered（按该目标的速度排序，谁快谁在前）。
// 探测结论已经剔掉了"该目标明确不可用"的路径（地区不支持、年龄墙、内容不符），
// 这里直接拿来用即可，不再二次判断。
func (s *Server) candidates(target string) []*model.Node {
	ordered := s.prober.Ordered(target)
	if len(ordered) == 0 {
		return nil
	}
	byID := map[string]*model.Node{}
	for _, n := range s.pool.Active() {
		byID[n.ID] = n
	}
	now := time.Now()
	out := make([]*model.Node, 0, len(ordered))
	stale := false
	// usable 过滤掉熔断中的路径；探测已重新确认可用时顺手解除熔断。
	usable := func(id string, passed bool, at time.Time) bool {
		b, ok := s.brk[id]
		if !ok || !b.until.After(now) {
			return true
		}
		if passed && at.After(b.openedAt) {
			b.fails, b.until, b.openedAt = 0, time.Time{}, time.Time{}
			s.log.Info("探测恢复，解除熔断", "node", id)
			return true
		}
		return false
	}
	s.mu.Lock()
	for _, r := range ordered {
		n := byID[r.NodeID]
		if n == nil {
			continue
		}
		if !usable(r.NodeID, r.Pass(), r.At) {
			continue
		}
		if r.Stale {
			stale = true
		}
		out = append(out, n)
	}
	s.mu.Unlock()

	if stale || len(out) == 0 {
		// 结论过期或当前一个候选都没有，尽快安排下一轮探测。
		// 用 Kick 而不是 Trigger：这是程序自己发起、用户没点"立即探测"，时间轴不能标成手动。
		s.kickSoon(target)
	}
	return out
}

// kickMinInterval 限制程序自发 Kick 的最小间隔。
// 熔断打开后候选会持续为空，而每个失败请求都会走到这里；不节流会把
// 30 分钟一轮的探测拉成连续风暴，还会让"探测通过→解除熔断→再失败"振荡更快。
const kickMinInterval = 60 * time.Second

// kickSoon 按目标节流地触发一次探测插队；用户手动 Trigger 不受此限制。
func (s *Server) kickSoon(target string) {
	now := time.Now()
	s.mu.Lock()
	if last, ok := s.kickAt[target]; ok && now.Sub(last) < kickMinInterval {
		s.mu.Unlock()
		return
	}
	s.kickAt[target] = now
	s.mu.Unlock()
	s.prober.Kick(target)
}

// evictOutbound 关闭并删除节点的缓存出站。
// 真实拨号失败时调用：长连接型协议的底层连接可能已被回收，缓存对象不会自愈，
// 留着只会让后续请求继续瞬时失败（探测每轮新建出站，反而看不出这个问题）。
func (s *Server) evictOutbound(id string) {
	s.mu.Lock()
	ce, ok := s.cache[id]
	if ok {
		delete(s.cache, id)
	}
	s.mu.Unlock()
	if ok && ce.o != nil {
		_ = ce.o.Close()
	}
}

// stickyEntry 记录某个注册域当前绑定的节点。
// target 只用于"这个绑定是哪个目标挑出来的"——探测把节点剔除时按目标解绑。
type stickyEntry struct {
	node   string
	target string
	at     time.Time
}

// stickyTopN 是"可以分配"的候选窗口：只在最快的 N 条里挑，
// 既能让不同域名分担压力，又不会把流量分到明显更慢的线上。
const stickyTopN = 5

// stickyTTL 是绑定的空闲寿命：最后一次选路命中之后，60 秒内没有新请求就释放。
//
// 之前是 30 分钟滑动续期，等于"只要这个站还在用就永远抱着同一条线"。
// 问题是坏路径也被抱着不放：一条 3 秒的慢线被绑给 x.com 之后，
// 用户在 X 上一直有请求，绑定就永远不过期，整个站都打不开。
//
// 60 秒的取舍：
//   - 一个页面加载期间的几十条连接仍会命中同一条线（不会自己打自己）；
//   - 用户离开这个站超过一分钟，绑定就放掉，下次进来重新按当时的速度排序挑；
//   - 节点池很小的时候，重新挑大概率还是挑回同一条（按占用最少挑），
//     所以并不会"每次刷新就换节点"。
const stickyTTL = 60 * time.Second

// stickyOrder 按"注册域 → 节点"重排候选：
//
//   - 同一注册域固定一条线（x.com 一直走同一条，不会来回跳）；
//   - 不同注册域优先挑当前被占用最少的候选；
//   - 分配范围只限最快的 stickyTopN 条，慢节点不会因为"要分散"被硬塞流量。
//
// 注意作用对象是"注册域"而不是目标名：video.twimg.com 与 twimg.com 归一个域，
// github.com 与 codeload.github.com 归一个域，站点的一堆域名才会自然分到不同节点。
func (s *Server) stickyOrder(host string, cands []*model.Node, target string) []*model.Node {
	if len(cands) <= 1 {
		return cands
	}
	key := registrableDomain(host)
	if key == "" {
		return cands
	}
	top := cands
	if len(top) > stickyTopN {
		top = top[:stickyTopN]
	}
	now := time.Now()
	idx := -1
	s.mu.Lock()
	if e, ok := s.sticky[key]; ok && now.Sub(e.at) <= stickyTTL {
		for i, n := range top {
			if n.ID == e.node {
				idx = i
				s.sticky[key] = stickyEntry{node: e.node, target: target, at: now}
				break
			}
		}
	}
	if idx < 0 {
		// 还没绑定、绑定过期，或绑定的节点已经掉出前 N：重新挑一条最闲的。
		load := make(map[string]int, len(s.sticky))
		for k, e := range s.sticky {
			if k != key && now.Sub(e.at) <= stickyTTL {
				load[e.node]++
			}
		}
		best, bestLoad := 0, -1
		for i, n := range top {
			l, ok := load[n.ID]
			if !ok {
				l = 0
			}
			if bestLoad < 0 || l < bestLoad {
				best, bestLoad = i, l
			}
		}
		idx = best
		s.sticky[key] = stickyEntry{node: top[idx].ID, target: target, at: now}
	}
	s.mu.Unlock()
	if idx <= 0 {
		return cands
	}
	out := make([]*model.Node, 0, len(cands))
	out = append(out, cands[idx])
	for i, n := range cands {
		if i != idx {
			out = append(out, n)
		}
	}
	return out
}

// twoLevelSuffix 是常见的二级公共后缀，用来把 a.com.cn 这类域名的注册域算对。
var twoLevelSuffix = map[string]bool{
	"com.cn": true, "net.cn": true, "org.cn": true, "gov.cn": true, "edu.cn": true,
	"com.hk": true, "com.tw": true, "com.sg": true, "com.au": true, "co.uk": true,
	"co.jp": true, "co.kr": true, "com.br": true, "com.mx": true, "co.in": true,
}

// registrableDomain 取注册域：video.twimg.com → twimg.com，codeload.github.com → github.com。
// 不引公共后缀库（armv7 二进制已经够大），用一张常见后缀表就够覆盖被代理的站点。
func registrableDomain(host string) string {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" || net.ParseIP(host) != nil {
		return ""
	}
	parts := strings.Split(host, ".")
	if len(parts) <= 2 {
		return host
	}
	last2 := parts[len(parts)-2] + "." + parts[len(parts)-1]
	if twoLevelSuffix[last2] && len(parts) >= 3 {
		return parts[len(parts)-3] + "." + last2
	}
	return last2
}

func (s *Server) outboundFor(n *model.Node) (outbound.Outbound, error) {
	s.mu.Lock()
	if ce, ok := s.cache[n.ID]; ok && ce.usable(n) {
		s.mu.Unlock()
		return ce.o, nil
	}
	s.mu.Unlock()

	o, err := outbound.Build(n, s.dial, s.log)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if ce, ok := s.cache[n.ID]; ok && ce.usable(n) {
		s.mu.Unlock()
		o.Close()
		return ce.o, nil
	}
	old := s.cache[n.ID]
	s.cache[n.ID] = cachedOutbound{o: o, node: n, at: time.Now()}
	s.mu.Unlock()
	if old.o != nil {
		old.o.Close()
	}
	return o, nil
}

func (s *Server) recordSuccess(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != "" {
		s.usedAt[id] = time.Now()
	}
	if b, ok := s.brk[id]; ok {
		b.fails = 0
		b.until = time.Time{}
	}
}

func (s *Server) recordFailure(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.brk[id]
	if !ok {
		b = &breaker{}
		s.brk[id] = b
	}
	b.fails++
	if s.rtOpts().BreakerFailures > 0 && b.fails >= s.rtOpts().BreakerFailures {
		now := time.Now()
		b.until = now.Add(s.rtOpts().BreakerCooldown.Std())
		b.openedAt = now
		b.fails = 0
		s.log.Info("节点进入冷却", "node", id, "cooldown", s.rtOpts().BreakerCooldown.Std().String())
	}
}

// Binding 是一条"注册域 → 节点"的绑定快照，Web UI 用它展示并支持手动解绑。
type Binding struct {
	Domain string `json:"domain"`
	Node   string `json:"node"`
	Target string `json:"target"`
	Age    int    `json:"age_sec"`
	Expire int    `json:"expire_sec"`
}

// Bindings 返回当前仍有效的绑定（按域名排序）。
// 绑定是纯内存状态：过期的直接不返回，不必等下一轮选路顺手清理。
func (s *Server) Bindings() []Binding {
	now := time.Now()
	s.mu.Lock()
	out := make([]Binding, 0, len(s.sticky))
	for k, e := range s.sticky {
		age := now.Sub(e.at)
		if age > stickyTTL {
			delete(s.sticky, k)
			continue
		}
		out = append(out, Binding{
			Domain: k, Node: e.node, Target: e.target,
			Age: int(age.Seconds()), Expire: int((stickyTTL - age).Seconds()),
		})
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out
}

// Unbind 解除某个注册域的绑定；下一次选路会重新挑一条。
func (s *Server) Unbind(domain string) bool {
	key := registrableDomain(domain)
	if key == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sticky[key]; !ok {
		return false
	}
	delete(s.sticky, key)
	return true
}

// UnbindAll 清空全部绑定。
func (s *Server) UnbindAll() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.sticky)
	s.sticky = map[string]stickyEntry{}
	return n
}

// DropNode 删除所有指向该节点的绑定（节点被采集清理、停用、或在存活层被判死时调用），
// 同时淘汰它的缓存出站与熔断状态：节点已经不可用或被停用，这些运行时状态没有保留价值。
func (s *Server) DropNode(nodeID string) int {
	n := s.dropBindings(func(e stickyEntry) bool { return e.node == nodeID })
	s.evictOutbound(nodeID)
	s.mu.Lock()
	delete(s.brk, nodeID)
	delete(s.usedAt, nodeID)
	s.mu.Unlock()
	return n
}

// DropTargetNodes 删除"某个目标本轮不再通过"的节点的绑定。
// 需求：业务目标把节点剔除了，原来挂在这个节点上的域名要自动松手，
// 否则会一直往一条已经不通的线上打。
func (s *Server) DropTargetNodes(target string, nodeIDs []string) int {
	if len(nodeIDs) == 0 {
		return 0
	}
	bad := make(map[string]bool, len(nodeIDs))
	for _, id := range nodeIDs {
		bad[id] = true
	}
	return s.dropBindings(func(e stickyEntry) bool { return e.target == target && bad[e.node] })
}

func (s *Server) dropBindings(match func(stickyEntry) bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, e := range s.sticky {
		if match(e) {
			delete(s.sticky, k)
			n++
		}
	}
	return n
}

// busyRate 是"算得上在跑流量"的下行速率阈值（每秒字节）。
// 低于它的多半是空闲保活、心跳、网页零碎请求，让路没有意义。
const busyRate = 128 << 10

// busy 判断现在是否真的有流量在跑：有活跃连接，且最近 3 秒的平均上下行
// 超过 busyRate。取平均是为了滤掉一次几 MB 的瞬时突发。
func (t *connTrack) busy() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.active) == 0 || len(t.rate) == 0 {
		return false
	}
	n := 3
	if len(t.rate) < n {
		n = len(t.rate)
	}
	var sum int64
	for _, p := range t.rate[len(t.rate)-n:] {
		sum += p.Down + p.Up
	}
	return sum/int64(n) > busyRate
}

// Busy 供探测调度判断"现在该不该让路"。
func (s *Server) Busy() bool {
	if s == nil || s.conns == nil {
		return false
	}
	return s.conns.busy()
}

// RecentlyUsed 返回在 window 内成功连过的路径集合。
// 语义是"这条线最近真的在承载流量"，比"上次探测通过"更能说明它还活着。
func (s *Server) RecentlyUsed(window time.Duration) map[string]bool {
	now := time.Now()
	out := map[string]bool{}
	s.mu.Lock()
	for id, at := range s.usedAt {
		if now.Sub(at) <= window {
			out[id] = true
		}
	}
	s.mu.Unlock()
	return out
}

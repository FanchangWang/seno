package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/rule"
	"github.com/FanchangWang/seno/internal/sched"
	"github.com/FanchangWang/seno/internal/store"
)

// TriggerDebounce 是手动/配置变更触发的去抖时间（需求 8.5）。
const TriggerDebounce = 2 * time.Second

// Scheduler 负责按目标周期做探测，并保存每个"目标 + 路径"的最新结论。
//
// 它只决定"哪些路径能用"，不做选路；选路在 runtime。
type Scheduler struct {
	dial    *netx.Dialer
	pool    *pool.Pool
	store   *store.Store
	cfg     config.Probe
	cfgMu   sync.RWMutex
	targets func() map[string]*rule.Target
	log     *slog.Logger
	runner  *Runner

	// sem 是全局并发闸门；用 atomic.Value 存 chan，热改并发数时整体替换。
	sem atomic.Value
	// sctx 供 Reconcile 拉起新目标的循环。
	sctx context.Context

	mu      sync.RWMutex
	results map[string]map[string]*Result
	order   map[string][]*Result
	lastRun map[string]time.Time
	lastErr map[string]string
	// validated 记录"够用跳过"那一轮的时刻：这一轮没真测，但通过集里已有足够多
	// 的线在承载真实流量，结论等同于被流量证实过。
	// 没有它，跳过不刷新任何时间戳，结论会一直停在过期状态：每次查候选都判过期、
	// 每次都触发一轮 0ms 的空转，时间轴上刷出一串假的"手动探测"。
	validated map[string]time.Time
	running   map[string]bool
	// queue 是进程内唯一的串行调度器：所有目标探测与订阅源拉取同一条队列，
	// 同一时刻只跑一条，按优先级取（204 存活层 → 订阅源 → 业务目标）。
	queue *sched.Queue
	// progress 记录每个目标当前这一轮的进度，供 Web UI 显示"探测中/等待探测"。
	progress map[string]*Progress
	// emptyRounds 记录连续"整轮无通过路径"的次数，用于单轮抖动时保留上一轮结论。
	emptyRounds map[string]int
	// deadRounds 记录每条路径在存活层（default）上连续失败的轮数。
	// 连续 deadAfter 轮不通就判死：不再优先占用探测预算，但仍留在池里等下一轮
	// （订阅源刷新、线路恢复都可能让它回来，直接删节点是不可逆的）。
	deadRounds map[string]int
	started    bool
	// loops 记录已经拉起循环的目标，Reconcile 只补新增的，避免重复起 goroutine。
	loops map[string]bool
	// sigs 记录每个目标上一次生效的配置签名：只有真的改了 url/判定/档位等
	// 才触发重探，保存规则或无关目标时不能把所有目标一起翻一遍。
	sigs map[string]string
	// warmup 是"存活层首轮跑完"的信号，启动流程靠它放行代理请求。
	// 预热就是 default 自己的首轮周期任务，不再另起一条一次性任务。
	warmup chan struct{}
	// paused 为真时周期轮次自动跳过（内存看门狗触发降级时用），手动触发仍然生效。
	paused atomic.Bool
	// onDrop 在本轮结论落地后通知"哪些路径被剔除了"：
	// target 为空表示存活层判死（按节点全量解绑），否则只解绑该目标上的绑定。
	onDrop func(target string, nodeIDs []string)
	// used 返回 window 内成功连过的路径集合，用于"够用就跳过整轮"。
	used func(window time.Duration) map[string]bool
}

// Progress 是一个目标当前这一轮探测的进度快照。
type Progress struct {
	Target  string    `json:"target"`
	Running bool      `json:"running"`
	Total   int       `json:"total"`
	Done    int       `json:"done"`
	Pass    int       `json:"pass"`
	Active  []string  `json:"active"`
	Started time.Time `json:"started_at,omitempty"`
	LastRun time.Time `json:"last_run,omitempty"`
}

// NewScheduler 构造调度器。targets 用函数注入，便于后续热更新规则。
func NewScheduler(dial *netx.Dialer, p *pool.Pool, st *store.Store, cfg config.Probe,
	targets func() map[string]*rule.Target, log *slog.Logger) *Scheduler {
	if log == nil {
		log = slog.Default()
	}
	s := &Scheduler{
		dial: dial, pool: p, store: st, cfg: cfg, targets: targets, log: log,
		runner:    NewRunner(dial, log, cfg.MaxBytes.Int64(), cfg.Timeout.Std()),
		results:   map[string]map[string]*Result{},
		order:     map[string][]*Result{},
		lastRun:   map[string]time.Time{},
		lastErr:   map[string]string{},
		validated: map[string]time.Time{},
		running:   map[string]bool{},
		progress:  map[string]*Progress{},
		loops:     map[string]bool{},

		emptyRounds: map[string]int{},
		deadRounds:  map[string]int{},
	}
	s.queue = sched.New(log)
	// 内存降级时暂停周期任务；手动触发在队列内部被豁免。
	s.queue.SetPaused(func() bool { return s.paused.Load() })
	s.sem.Store(make(chan struct{}, s.concurrency(cfg)))
	return s
}

// Queue 返回进程内的调度队列。订阅源拉取等周期任务要挂到同一条队列上，
// 否则"同一时刻只跑一条探测"就不成立。
func (s *Scheduler) Queue() *sched.Queue { return s.queue }

// Start 把每个目标注册进统一调度队列并开始调度。
// default 用 probe.default_interval，其余按目标自己的 interval；
// 首轮按"上次结论还差多久"决定是否马上跑。
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.sctx = ctx
	s.mu.Unlock()

	for name := range s.targets() {
		s.startLoop(ctx, name, false)
	}
	// 队列自己一条 goroutine：所有任务串行，不会互相抢带宽。
	go s.queue.Start(ctx)
}

// startLoop 把一个目标注册进调度队列（已存在则跳过）。
// immediate 为真时首轮不看"上次结论还差多久"，立刻到期（启动预热用）。
func (s *Scheduler) startLoop(ctx context.Context, name string, immediate bool) {
	// remaining 自己会拿读锁，必须在持写锁之前算。
	delay := TriggerDebounce
	firstRun := immediate
	if immediate {
		delay = 0
	} else if d, ok := s.remaining(name); ok {
		delay = d
	} else {
		// 没有任何结论才叫"首轮"；结论过期按定时算（下一轮本来就该到点）。
		s.mu.RLock()
		_, has := s.results[name]
		s.mu.RUnlock()
		firstRun = !has
	}
	s.mu.Lock()
	if s.loops[name] {
		s.mu.Unlock()
		return
	}
	s.loops[name] = true
	s.mu.Unlock()

	initTrig := ""
	if firstRun {
		initTrig = sched.TriggerStartup
	}
	s.queue.Add(sched.Job{
		Name:        name,
		Label:       s.label(name),
		Priority:    s.priority(name),
		Delay:       delay,
		InitTrigger: initTrig,
		Interval: func() time.Duration {
			if t := s.target(name); t != nil {
				return s.interval(t)
			}
			return 30 * time.Minute
		},
		Run:    func(ctx context.Context) { s.runCycle(ctx, name) },
		Detail: func() string { return s.detail(name) },
	})
}

// label 给目标起一个中文名，概览页的调度时间轴直接显示它。
// 名字由目标推导，所以新增目标不用改前端。
func (s *Scheduler) label(name string) string {
	if name == rule.DefaultTarget {
		return "存活探测（204）"
	}
	return "目标探测 · " + name
}

// detail 是时间轴每行末尾的摘要：最近一轮通过了几条。
func (s *Scheduler) detail(name string) string {
	s.mu.RLock()
	n := len(s.order[name])
	s.mu.RUnlock()
	if n == 0 {
		return "本轮无通过"
	}
	if name == rule.DefaultTarget {
		return fmt.Sprintf("存活 %d 条", n)
	}
	return fmt.Sprintf("通过 %d 条", n)
}

// StartWarm 让存活层的第一轮立刻跑，返回这一轮跑完的信号。
//
// 预热以前是一条独立的一次性任务（probe:warm:default），default 的周期任务另有
// 一份：周期任务的 Delay 在注册那一刻就按"上次结论还差多久到期"算死了，预热跑完
// 只刷新结论，不会重排它，于是启动几分钟后同一个目标又整轮跑一遍，白烧一次带宽。
// 现在预热就是 default 自己的首轮：一条任务、一个名字、跑完自然按 interval 排下一轮。
//
// 必须在 Start 之前调用：队列按优先级挑同时到期的任务，先入队才排得最前。
func (s *Scheduler) StartWarm(name string) <-chan struct{} {
	if s.target(name) == nil {
		return nil
	}
	done := make(chan struct{})
	s.mu.Lock()
	s.warmup = done
	s.mu.Unlock()
	s.startLoop(context.Background(), name, true)
	return done
}

// finishWarm 在第一轮跑完后关掉预热信号（只关一次）。
// 目标被删掉、被跳过这类情况也要关：启动流程等的是一个明确的"这轮结束了"。
func (s *Scheduler) finishWarm(name string) {
	if name != rule.DefaultTarget {
		return
	}
	s.mu.Lock()
	ch := s.warmup
	s.warmup = nil
	s.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// priority 决定目标在队列里的位置：存活层最先，业务目标其次。
// 存活层给出"哪些节点活着"，业务目标的候选直接来自它，所以必须排在前面。
func (s *Scheduler) priority(name string) int {
	if name == rule.DefaultTarget {
		return sched.PriorityAlive
	}
	return sched.PriorityTarget
}

// runCycle 是队列里真正的一轮：够用就跳过，否则跑完整一轮。
// 让路（有流量）与内存降级由队列统一处理，这里不再各自判。
func (s *Scheduler) runCycle(ctx context.Context, name string) {
	defer s.finishWarm(name)
	t := s.target(name)
	if t == nil {
		s.log.Info("探测目标已移除，注销调度任务", "target", name)
		s.queue.Remove(name)
		s.mu.Lock()
		delete(s.loops, name)
		s.mu.Unlock()
		return
	}
	if s.skipIfEnough(name) {
		now := time.Now()
		s.mu.Lock()
		s.lastRun[name] = now
		s.validated[name] = now
		s.mu.Unlock()
		s.log.Info("已有足够的路径在用，跳过本轮探测", "target", name)
		return
	}
	s.RunOnce(ctx, name)
}

// Reconcile 让循环集合与当前目标表对齐：新增目标立即拉起循环（首轮自己跑），
// 已被改配置的目标立即重探，其余目标维持原有节奏不动。
// 规则/目标热保存后调用。
func (s *Scheduler) Reconcile() {
	s.mu.Lock()
	ctx := s.sctx
	started := s.started
	s.mu.Unlock()
	if !started || ctx == nil {
		return
	}
	tg := s.targets()
	changed := s.changedTargets(tg)
	for name := range tg {
		s.startLoop(ctx, name, false)
	}
	// 目标被删掉后把调度任务一并注销，别留一条空转的周期任务。
	s.mu.Lock()
	for name := range s.loops {
		if _, ok := tg[name]; !ok {
			delete(s.loops, name)
			s.queue.Remove(name)
		}
	}
	s.mu.Unlock()
	for _, name := range changed {
		s.log.Info("目标配置已变更，重新探测", "target", name)
		s.Kick(name)
	}
}

// changedTargets 更新各目标的配置签名，返回"配置真的改过"的目标名。
// 首次见到的目标不算变化：它的循环起来后会自己跑首轮。
func (s *Scheduler) changedTargets(tg map[string]*rule.Target) []string {
	var changed []string
	s.mu.Lock()
	if s.sigs == nil {
		s.sigs = map[string]string{}
	}
	for name, t := range tg {
		sig := targetSig(t)
		old, ok := s.sigs[name]
		s.sigs[name] = sig
		if ok && old != sig {
			changed = append(changed, name)
		}
	}
	for name := range s.sigs {
		if _, ok := tg[name]; !ok {
			delete(s.sigs, name)
		}
	}
	s.mu.Unlock()
	sort.Strings(changed)
	return changed
}

// targetSig 把影响探测结论的字段压成签名（探哪些路径、用什么 URL 与判定）。
// json 序列化对字段顺序与 map 顺序都是稳定的。
func targetSig(t *rule.Target) string {
	b, err := json.Marshal(t)
	if err != nil {
		return fmt.Sprintf("%+v", *t)
	}
	return string(b)
}

// SetOnDrop 注册"剔除路径"回调（域名-节点绑定要跟着释放）。
func (s *Scheduler) SetOnDrop(f func(target string, nodeIDs []string)) { s.onDrop = f }

// SetBusy 注入"现在有流量在跑"的判断。周期轮次整体让路由调度队列统一执行：
// 队列持有一个 busy 判断，等待期间不动到期时间，忙完立刻补上这一轮。
func (s *Scheduler) SetBusy(f func() bool) {
	s.queue.SetBusy(f)
}

// SetRecentlyUsed 注入"最近成功用过的路径"，用于够用即跳过。
func (s *Scheduler) SetRecentlyUsed(f func(window time.Duration) map[string]bool) { s.used = f }

// SetOptions 热更新探测参数：并发数、超时、单目标路径上限、下载上限、周期等。
func (s *Scheduler) SetOptions(cfg config.Probe) {
	s.cfgMu.Lock()
	s.cfg = cfg
	s.cfgMu.Unlock()

	if old, _ := s.sem.Load().(chan struct{}); cap(old) != s.concurrency(cfg) {
		s.sem.Store(make(chan struct{}, s.concurrency(cfg)))
	}
	// 只改数值，不重建 Runner：重建会把内存里的探测结论一起丢掉，
	// 用户改一下"测速下载上限"就得等一整轮重新探测。
	s.mu.Lock()
	s.runner.SetLimits(cfg.MaxBytes.Int64(), cfg.Timeout.Std())
	s.mu.Unlock()
}

func (s *Scheduler) concurrency(cfg config.Probe) int {
	if cfg.Concurrency < 1 {
		return 4
	}
	return cfg.Concurrency
}

// conf 返回当前探测参数（热更新安全）。
func (s *Scheduler) conf() config.Probe {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg
}

// gate 返回当前并发闸门。
func (s *Scheduler) gate() chan struct{} {
	return s.sem.Load().(chan struct{})
}

// runnerOf 返回当前探测器（下载上限变化时会整体替换）。
func (s *Scheduler) runnerOf() *Runner {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.runner
}

func (s *Scheduler) target(name string) *rule.Target {
	if s.targets == nil {
		return nil
	}
	return s.targets()[name]
}

func (s *Scheduler) interval(t *rule.Target) time.Duration {
	cfg := s.conf()
	if t.Name == rule.DefaultTarget && cfg.DefaultInterval.Std() > 0 {
		return cfg.DefaultInterval.Std()
	}
	if t.Interval.Std() > 0 {
		return t.Interval.Std()
	}
	return 30 * time.Minute
}

// remaining 返回距离目标下一个探测周期还差多久。
// 没有结论（或结论已超过一个周期）时返回 ok=false，调用方应尽快跑首轮。
func (s *Scheduler) remaining(name string) (time.Duration, bool) {
	t := s.target(name)
	if t == nil || !t.IsEnabled() {
		return 0, false
	}
	s.mu.RLock()
	last := s.lastRun[name]
	_, has := s.results[name]
	s.mu.RUnlock()
	if !has || last.IsZero() {
		return 0, false
	}
	iv := s.interval(t)
	el := time.Since(last)
	if el >= iv {
		return 0, false
	}
	left := iv - el
	if left < TriggerDebounce {
		left = TriggerDebounce
	}
	return left, true
}

// Restore 从持久层恢复上一轮的探测结论（进程重启后继承，需求：重启不该丢结论）。
//
// 只恢复 stale_after 以内的记录：再旧的结论已经没有任何参考价值，留着反而会让
// 选路拿几天前的数据去试；这类目标当作"没有数据"，loop 的首轮会立刻探测。
func (s *Scheduler) Restore(ctx context.Context) (int, error) {
	if s.store == nil {
		return 0, nil
	}
	rows, err := s.store.LatestProbeResults(ctx)
	if err != nil {
		return 0, err
	}
	now := time.Now()
	window := s.conf().StaleAfter.Std()
	if window <= 0 {
		window = 30 * time.Minute
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, row := range rows {
		t := s.target(row.Target)
		if t == nil || !t.IsEnabled() {
			continue
		}
		at := time.Unix(row.TS, 0)
		if now.Sub(at) > window {
			continue
		}
		id := strings.TrimPrefix(row.Path, "node:")
		if id == "" {
			continue
		}
		if s.results[row.Target] == nil {
			s.results[row.Target] = map[string]*Result{}
		}
		s.results[row.Target][id] = &Result{
			Target: row.Target, NodeID: id, Status: row.Status, Code: row.HTTPCode,
			TTFB: int64(row.TTFB), Total: int64(row.Elapsed), Bytes: row.Bytes,
			Speed: row.Speed, Err: row.Reason, At: at,
			Region: row.Region, RegionName: row.RegionName,
		}
		if at.After(s.lastRun[row.Target]) {
			s.lastRun[row.Target] = at
		}
		n++
	}
	// 重建每个目标的 PASS 顺序（含速度/延迟排序）。
	for name := range s.results {
		s.refreshOrderLocked(name)
	}
	return n, nil
}

// ForceRescan 丢弃内存里的全部结论并立即重新探测所有目标。
// 供启动参数 --force-probe 与 Web UI 的"重新探测"使用。
func (s *Scheduler) ForceRescan() {
	s.mu.Lock()
	s.results = map[string]map[string]*Result{}
	s.order = map[string][]*Result{}
	s.lastRun = map[string]time.Time{}
	s.lastErr = map[string]string{}
	s.validated = map[string]time.Time{}
	s.emptyRounds = map[string]int{}
	s.mu.Unlock()
	s.TriggerAll()
}

// ForceRescanTarget 只丢弃指定目标的结论并立即重探，其它目标不受影响。
// 返回 false 表示目标不存在。
func (s *Scheduler) ForceRescanTarget(name string) bool {
	if s.target(name) == nil {
		return false
	}
	s.mu.Lock()
	delete(s.results, name)
	delete(s.order, name)
	delete(s.lastRun, name)
	delete(s.lastErr, name)
	delete(s.validated, name)
	delete(s.emptyRounds, name)
	// progress 不在这里重置：RunOnce 一开头会用 setTotal 覆盖 total，
	// 提前清零会让界面闪一下"探测中 8/0"这种没有分母的状态。
	s.mu.Unlock()
	s.Trigger(name)
	return true
}

// Trigger 让目标立刻跑一轮（手动"立即探测"），插队到所有周期任务之前。
// 队列里还没有这个目标（刚热更新出来的）就先注册再插队。
func (s *Scheduler) Trigger(name string) {
	if s.target(name) == nil {
		return
	}
	if !s.queue.Trigger(name) {
		// 新目标的循环还没注册：先注册（不强制立即跑），再插队，
		// 免得"注册"这一步按 remaining 把这次手动触发推迟到下一个周期。
		s.startLoop(s.sctx, name, true)
		s.queue.Trigger(name)
	}
}

// Kick 让目标尽快重探一轮，但不打"手动"标记。
// 程序自己发现该重探时走这里（结论过期、目标配置变更）；用户点"立即探测"走 Trigger。
// 队列里还没有这个目标就先注册（按立即到期），注册本身就会把它排进来。
func (s *Scheduler) Kick(name string) {
	if s.target(name) == nil {
		return
	}
	if !s.queue.Kick(name) {
		s.startLoop(s.sctx, name, true)
	}
}

// Nudge 把目标的下一次探测提前到"现在"，但不插队（让路规则不变）：
// 节点池新进了路径，存活结论就旧了，不提前的话新节点要等一个完整周期才出现在列表里。
func (s *Scheduler) Nudge(name string) {
	if s.target(name) == nil {
		return
	}
	if !s.queue.Nudge(name) {
		// 队列里还没有这个目标的循环，按"立即跑一轮"注册即可。
		s.startLoop(s.sctx, name, true)
	}
}

// TriggerAll 让所有目标尽快跑一轮。
func (s *Scheduler) TriggerAll() {
	for name := range s.targets() {
		s.Trigger(name)
	}
}

// Pause 暂停周期轮次（手动触发不受影响）；内存越界时由看门狗调用。
func (s *Scheduler) Pause() { s.paused.Store(true) }

// Resume 恢复周期轮次。
func (s *Scheduler) Resume() { s.paused.Store(false) }

// Paused 报告当前是否处于降级暂停状态。
func (s *Scheduler) Paused() bool { return s.paused.Load() }

// RunOnce 立即对目标跑一轮探测，返回结论条数。
//
// 阶段六的收敛策略（用户明确要求"上轮可用的先测、够数就停"）：
//  1. 先测本目标上一轮通过的路径（它们最可能继续通过）；
//  2. 累计通过数达到 min_healthy（默认 3）就收工，不再惊动后续候选；
//  3. 不够才按 default 的 TTFB 顺序补测其余存活路径，直到预算用完；
//  4. 判定结束后串行做下载测速 —— 并发下载会互相抢带宽，测出来的速度没有意义。
func (s *Scheduler) RunOnce(ctx context.Context, name string) int {
	t := s.target(name)
	if t == nil || !t.IsEnabled() {
		return 0
	}
	s.mu.Lock()
	if s.running[name] {
		s.mu.Unlock()
		return 0
	}
	s.running[name] = true
	s.progress[name] = &Progress{Target: name, Running: true, Started: time.Now()}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running[name] = false
		s.lastRun[name] = time.Now()
		if p := s.progress[name]; p != nil {
			p.Running = false
			p.Active = nil
			p.LastRun = s.lastRun[name]
		}
		s.mu.Unlock()
	}()

	first, rest := s.selectNodes(t)
	if len(first) == 0 && len(rest) == 0 {
		s.recordEmpty(name)
		return 0
	}
	budget := t.Budget
	if budget <= 0 {
		budget = s.conf().MaxPathsPerTarget
	}
	if budget <= 0 {
		budget = len(first) + len(rest)
	}
	minHealthy := t.MinHealthy
	if minHealthy <= 0 {
		minHealthy = defaultMinHealthy
	}
	total := len(first) + len(rest)
	if total > budget {
		total = budget
	}
	s.setTotal(name, total)

	batch := make(map[string]*Result, total)
	var mu sync.Mutex
	// 存活层（default）要得到"全池哪些路径活着"的完整结论，不能凑够就停；
	// 业务目标才走"够 min_healthy 就收工"的策略。
	stopAt := minHealthy
	if t.Name == rule.DefaultTarget {
		stopAt = 0
	}
	tested := s.probeList(ctx, t, first, batch, &mu, budget, 0)
	if countPass(batch) < minHealthy || t.Name == rule.DefaultTarget {
		tested += s.probeList(ctx, t, rest, batch, &mu, budget-tested, stopAt)
	}

	s.downloadPass(ctx, t, batch)

	s.storeBatch(t, batch)
	return len(batch)
}

// defaultMinHealthy 是"凑够几条就算这轮够用"的默认值。
const defaultMinHealthy = 3

// skipIfEnough 判断这个目标能不能整轮跳过。
//
// 口径是"上一轮的通过集里，已经有 minHealthy 条在最近一个周期内真的连通过"：
// 说明这几条线一直在承载流量，它们活着这件事已经被真实使用证实了，
// 再跑一轮只是重复验证，白白占带宽。
//
// 存活层（default）永远不跳：它负责判死，跳过就没人给全池下结论了。
func (s *Scheduler) skipIfEnough(name string) bool {
	t := s.target(name)
	if t == nil || t.Name == rule.DefaultTarget || s.used == nil {
		return false
	}
	if !t.IsEnabled() {
		return false
	}
	minHealthy := t.MinHealthy
	if minHealthy <= 0 {
		minHealthy = defaultMinHealthy
	}
	s.mu.RLock()
	pass := make([]string, 0, len(s.order[name]))
	for _, r := range s.order[name] {
		if r != nil {
			pass = append(pass, r.NodeID)
		}
	}
	s.mu.RUnlock()
	if len(pass) < minHealthy {
		return false
	}
	used := s.used(s.interval(t))
	n := 0
	for _, id := range pass {
		if used[id] {
			n++
			if n >= minHealthy {
				return true
			}
		}
	}
	return false
}

// deadAfter 是"连续多少轮不通就判死"的阈值（需求：连续 3 轮全挂）。
const deadAfter = 3

// probeList 并发探测一批路径，返回实际发出的条数。
//
// stopAt > 0 时，累计通过数一到它就不再取新候选（已经在跑的那几条照常收尾）。
// 这是"省资源"的关键：上轮已经有 3 条可用时，剩下几十条路径一个请求都不发。
func (s *Scheduler) probeList(ctx context.Context, t *rule.Target, list []*model.Node,
	batch map[string]*Result, mu *sync.Mutex, budget, stopAt int) int {
	if budget <= 0 || len(list) == 0 {
		return 0
	}
	gate := s.gate()
	runner := s.runnerOf()
	var wg sync.WaitGroup
	tested := 0
	for _, n := range list {
		if tested >= budget {
			break
		}
		// batch 由已在跑的 goroutine 持 mu 写入，这里读它必须同样持锁：
		// 无锁读一边写一边删就是 Go 的并发 map 致命错误，不是"偶尔读到旧值"。
		if stopAt > 0 {
			mu.Lock()
			enough := countPass(batch) >= stopAt
			mu.Unlock()
			if enough {
				break
			}
		}
		n := n
		gate <- struct{}{}
		tested++
		wg.Add(1)
		s.markActive(t.Name, n.ID, true)
		go func() {
			defer wg.Done()
			defer func() { <-gate }()
			res := runner.Probe(ctx, t, n)
			mu.Lock()
			batch[n.ID] = res
			mu.Unlock()
			s.finishOne(t.Name, n.ID, res.Pass())
		}()
	}
	wg.Wait()
	return tested
}

// countPass 数一批结论里通过了几条。
func countPass(batch map[string]*Result) int {
	n := 0
	for _, r := range batch {
		if r != nil && r.Pass() {
			n++
		}
	}
	return n
}

// downloadPass 对通过且配置了 download_url 的路径串行测速。
// 速度只用于排名，测不动不影响"通过"这个结论。
func (s *Scheduler) downloadPass(ctx context.Context, t *rule.Target, batch map[string]*Result) {
	if !t.HasDownload() {
		return
	}
	runner := s.runnerOf()
	for id, res := range batch {
		if res == nil || !res.Pass() {
			continue
		}
		n, ok := s.pool.Get(id)
		if !ok {
			continue
		}
		bytes, speed, err := runner.Download(ctx, t, n)
		res.Bytes, res.Speed = bytes, speed
		if err != nil {
			res.Err = "download: " + err.Error()
			s.log.Debug("下载测速失败", "target", t.Name, "path", id, "err", err)
		}
	}
}

// selectNodes 挑本轮候选，分成两组：
//
//	first —— 本目标上一轮通过的路径，按上轮排序（速度或 TTFB）；
//	rest  —— 其余候选（存活层的通过集合 ∪ 本目标历史通过），按 default 的 TTFB 升序。
func (s *Scheduler) selectNodes(t *rule.Target) (first, rest []*model.Node) {
	pool := s.pool.Active()
	byID := make(map[string]*model.Node, len(pool))
	for _, n := range pool {
		byID[n.ID] = n
	}

	s.mu.RLock()
	for _, r := range s.order[t.Name] {
		if n, ok := byID[r.NodeID]; ok {
			first = append(first, n)
		}
	}
	// alive 集合来自存活层（default 目标）；本目标上一轮通过也算，
	// 否则 default 偶尔超时的线路会从业务目标里凭空消失。
	alive := make(map[string]bool, len(byID))
	for _, r := range s.results[rule.DefaultTarget] {
		if r.Pass() {
			alive[r.NodeID] = true
		}
	}
	for _, r := range s.results[t.Name] {
		if r.Pass() {
			alive[r.NodeID] = true
		}
	}
	ttfb := make(map[string]int64, len(byID))
	for _, r := range s.results[rule.DefaultTarget] {
		ttfb[r.NodeID] = r.TTFB
	}
	dead := make(map[string]bool, len(s.deadRounds))
	for id, rounds := range s.deadRounds {
		if rounds >= deadAfter {
			dead[id] = true
		}
	}
	s.mu.RUnlock()
	// default 是存活层本身：它的候选必须是池里全部路径，不能先按"活着"过滤。
	if t.Name == rule.DefaultTarget {
		for id := range byID {
			alive[id] = true
		}
	}

	seen := make(map[string]bool, len(first))
	for _, n := range first {
		seen[n.ID] = true
	}
	for _, n := range pool {
		if seen[n.ID] || !alive[n.ID] {
			continue
		}
		rest = append(rest, n)
	}
	sort.SliceStable(rest, func(i, j int) bool {
		// 已判死的路径排到最后：它们仍会被测（线路可能恢复），
		// 但绝不占用前面的预算，这样"预算 12 条"里不会有 10 条是死的。
		di, dj := dead[rest[i].ID], dead[rest[j].ID]
		if di != dj {
			return dj
		}
		a, aok := ttfb[rest[i].ID]
		b, bok := ttfb[rest[j].ID]
		if aok != bok {
			return aok
		}
		if a != b {
			return a < b
		}
		return rest[i].ID < rest[j].ID
	})
	return first, rest
}

func (s *Scheduler) recordEmpty(name string) {
	s.mu.Lock()
	s.results[name] = map[string]*Result{}
	s.order[name] = nil
	s.emptyRounds[name] = 0
	s.mu.Unlock()
}

// setTotal 记录本轮要探测的路径总数。
func (s *Scheduler) setTotal(name string, total int) {
	s.mu.Lock()
	if p := s.progress[name]; p != nil {
		p.Total = total
	}
	s.mu.Unlock()
}

// markActive 维护"正在探测"的路径列表。
func (s *Scheduler) markActive(name, id string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.progress[name]
	if p == nil {
		return
	}
	if on {
		p.Active = append(p.Active, id)
		return
	}
	for i, v := range p.Active {
		if v == id {
			p.Active = append(p.Active[:i], p.Active[i+1:]...)
			return
		}
	}
}

// finishOne 在单条路径探测结束时更新进度里的已完成数与通过数。
func (s *Scheduler) finishOne(name, id string, pass bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.progress[name]
	if p == nil {
		return
	}
	for i, v := range p.Active {
		if v == id {
			p.Active = append(p.Active[:i], p.Active[i+1:]...)
			break
		}
	}
	p.Done++
	if pass {
		p.Pass++
	}
}

// Progress 返回全部目标的探测进度快照（按目标名排序）。
func (s *Scheduler) Progress() []Progress {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Progress, 0, len(s.progress))
	for _, p := range s.progress {
		cp := *p
		cp.Active = append([]string(nil), p.Active...)
		if cp.Active == nil {
			cp.Active = []string{}
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Target < out[j].Target })
	return out
}

// emptyKeepRounds 是"整轮无通过时仍沿用上一轮结论"的最大连续轮数。
const emptyKeepRounds = 3

// storeBatch 整轮替换结论，生成按速度/TTFB 排序的 PASS 列表，并异步落库。
//
// 整轮一个都不通过时保留上一轮结论：单轮抖动（某条线耗时偶尔超过 timeout、
// 某次握手失败）不该让所有国外流量立刻变成 NO_CANDIDATE。连续 emptyKeepRounds
// 轮都为空才真正清空，避免节点真的全挂时还在往死路上打。
func (s *Scheduler) storeBatch(t *rule.Target, batch map[string]*Result) {
	hasSpeed := t.DownloadURL != ""
	pass := make([]*Result, 0, len(batch))
	for _, r := range batch {
		if r.Pass() {
			pass = append(pass, r)
		}
	}
	sortResults(pass, hasSpeed)

	s.mu.Lock()
	// 先记下上一轮的通过集合，用于算出"这一轮被剔除的路径"。
	prevPass := make(map[string]bool, len(s.order[t.Name]))
	for _, r := range s.order[t.Name] {
		if r != nil {
			prevPass[r.NodeID] = true
		}
	}
	if t.Name == rule.DefaultTarget {
		// 存活层：通过就清零，失败就累加。判死只是"排到队尾"，不动节点本身。
		for id, r := range batch {
			if r != nil && r.Pass() {
				s.deadRounds[id] = 0
				continue
			}
			s.deadRounds[id]++
			if s.deadRounds[id] == deadAfter {
				s.log.Warn("路径连续多轮不通，判死（仍保留在池中）", "path", id, "rounds", deadAfter)
			}
		}
	}
	if len(pass) == 0 {
		s.emptyRounds[t.Name]++
		if prev := s.order[t.Name]; len(prev) > 0 && s.emptyRounds[t.Name] < emptyKeepRounds {
			s.mu.Unlock()
			s.log.Warn("本轮无通过路径，沿用上一轮结论",
				"target", t.Name, "keep", len(prev), "rounds", s.emptyRounds[t.Name])
			return
		}
	} else {
		s.emptyRounds[t.Name] = 0
	}
	s.results[t.Name] = batch
	s.order[t.Name] = pass
	s.mu.Unlock()

	// 本轮把上轮还在的路径踢出去了：让运行时把挂在这些路径上的域名绑定松掉。
	// 存活层（default）判死关系到所有目标，按节点全量解绑；业务目标只解自己的。
	if s.onDrop != nil {
		now := make(map[string]bool, len(pass))
		for _, r := range pass {
			now[r.NodeID] = true
		}
		var dropped []string
		for id := range prevPass {
			if !now[id] {
				dropped = append(dropped, id)
			}
		}
		if len(dropped) > 0 {
			target := t.Name
			if target == rule.DefaultTarget {
				target = ""
			}
			s.onDrop(target, dropped)
		}
	}

	total, ok := len(batch), 0
	for _, r := range pass {
		_ = r
		ok++
	}
	s.log.Info("探测完成", "target", t.Name, "paths", total, "pass", ok)

	if s.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, r := range batch {
			_ = s.store.AddProbeResult(ctx, store.ProbeRow{
				Target: r.Target, Path: "node:" + r.NodeID, TS: r.At.Unix(),
				Status: r.Status, HTTPCode: r.Code, TTFB: float64(r.TTFB),
				Bytes: r.Bytes, Elapsed: float64(r.Total), Speed: r.Speed, Reason: r.Err,
				Region: r.Region, RegionName: r.RegionName,
			})
		}
	}
}

// sortResults 按 8.4 排序：有下载数据时速度降序，否则 TTFB 升序。
func sortResults(list []*Result, hasSpeed bool) {
	sort.SliceStable(list, func(i, j int) bool {
		if hasSpeed && list[i].Speed != list[j].Speed {
			return list[i].Speed > list[j].Speed
		}
		if list[i].TTFB != list[j].TTFB {
			return list[i].TTFB < list[j].TTFB
		}
		return list[i].NodeID < list[j].NodeID
	})
}

// Alive 返回存活层（default 目标）当前通过的路径集合。
//
// 这是"节点列表"的唯一口径：204 探测通过才算活。default 还没有结论时返回 nil，
// 调用方据此决定是否放行全部（启动初期）还是当作全挂。
func (s *Scheduler) Alive() map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m := s.results[rule.DefaultTarget]
	if m == nil {
		return nil
	}
	out := make(map[string]bool, len(m))
	for id, r := range m {
		if r != nil && r.Pass() {
			out[id] = true
		}
	}
	return out
}

// Result 返回某路径在目标上的最新结论。
func (s *Scheduler) Result(target, nodeID string) *Result {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m := s.results[target]; m != nil {
		return m[nodeID]
	}
	return nil
}

// ProbeNode 立即探测单条路径，并把结论并入内存与持久层。
//
// Web UI 的"探测这一条"用它：只跑一个请求，不占用每目标预算，也不用等去抖；
// 结果与整轮探测同格式，所以节点页刷新后看到的就是它。
func (s *Scheduler) ProbeNode(ctx context.Context, target, nodeID string) (*Result, error) {
	t := s.target(target)
	if t == nil {
		return nil, fmt.Errorf("目标 %s 不存在", target)
	}
	if !t.IsEnabled() {
		return nil, fmt.Errorf("目标 %s 已停用", target)
	}
	n, ok := s.pool.Get(nodeID)
	if !ok {
		return nil, fmt.Errorf("节点 %s 不在池中", nodeID)
	}
	res := s.runner.Probe(ctx, t, n)

	s.mu.Lock()
	if s.results[target] == nil {
		s.results[target] = map[string]*Result{}
	}
	s.results[target][nodeID] = res
	if res.Pass() {
		s.emptyRounds[target] = 0
	}
	s.refreshOrderLocked(target)
	s.mu.Unlock()

	if s.store != nil {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.store.AddProbeResult(sctx, store.ProbeRow{
			Target: res.Target, Path: "node:" + res.NodeID, TS: res.At.Unix(),
			Status: res.Status, HTTPCode: res.Code, TTFB: float64(res.TTFB),
			Bytes: res.Bytes, Elapsed: float64(res.Total), Speed: res.Speed, Reason: res.Err,
			Region: res.Region, RegionName: res.RegionName,
		})
	}
	return res, nil
}

// refreshOrderLocked 按当前结论重建目标的 PASS 顺序（调用方需持有 s.mu）。
func (s *Scheduler) refreshOrderLocked(name string) {
	t := s.target(name)
	hasSpeed := t != nil && t.DownloadURL != ""
	m := s.results[name]
	pass := make([]*Result, 0, len(m))
	for _, r := range m {
		if r.Pass() {
			pass = append(pass, r)
		}
	}
	sortResults(pass, hasSpeed)
	s.order[name] = pass
}

// Results 返回目标上全部路径的最新结论（含失败），供节点页展示失败原因。
// 连每一条 Result 一起复制：只复制 map 的话，调用方拿到的还是调度器内部的指针，
// 改一个字段就会和下一轮探测抢同一块内存。
func (s *Scheduler) Results(target string) map[string]*Result {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m := s.results[target]
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]*Result, len(m))
	for k, v := range m {
		if v == nil {
			out[k] = nil
			continue
		}
		cp := *v
		out[k] = &cp
	}
	return out
}

// HasData 表示目标是否已有探测结论（哪怕是全失败）。
func (s *Scheduler) HasData(target string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.results[target]
	return ok
}

// Denied 返回该目标上被"业务级拒绝"的路径集合。
//
// 与"这次没连通"要分开：REGION_BLOCKED（Gemini 说这个地区不支持）、
// AGE_BLOCKED（X 要求年龄验证）、CONTENT_BLOCKED/CONTENT_TOO_SHORT（内容判据不符）
// 都是"这条路径对该目标本身就不可用"，选路也不能拿它去撞——否则面板上写着
// REGION_BLOCKED，实际流量还是走它，用户看到的就是"探测结果和真实访问对不上"。
//
// CONN_ERROR / TIMEOUT / STATUS_MISMATCH 不算：那可能只是一次抖动，
// 或者被目标站点的风控误杀，交给熔断器兜底。
func (s *Scheduler) Denied(target string) map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m := s.results[target]
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]bool, len(m))
	for id, r := range m {
		if r == nil || r.Pass() {
			continue
		}
		switch r.Status {
		case RegionBlocked, ContentBlocked, ContentTooShort:
			out[id] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Ordered 返回目标上通过的路径（已排序）。
// 超过 stale_after 的结果仍保留，但排在新鲜结果之后并标记 stale。
// nodeActive 判断节点此刻是否还能参与展示与选路：池里不存在、被停用或被标记 orphan
// 都算失效。探测结论会持久化并在重启后恢复，停用/删除后到下一轮探测之间，
// 内存与库里的旧结论仍在，所有读结论的出口都用它兜底过滤。
func (s *Scheduler) nodeActive(id string) bool {
	if s.pool == nil {
		return true
	}
	n, ok := s.pool.Get(id)
	if !ok {
		return false
	}
	if n.Status == "orphan" {
		return false
	}
	return n.Enabled == nil || *n.Enabled
}

// RemoveNode 在节点被停用或删除时清掉它在所有目标上的内存结论、排序与判死计数，
// 让目标页立刻不再显示该节点；持久化结论会在下一轮探测保存时被覆盖，
// 即使重启前没来得及覆盖，Ordered/Snapshot 也会按节点池状态兜底过滤。
func (s *Scheduler) RemoveNode(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.results {
		delete(m, id)
	}
	for name, order := range s.order {
		kept := order[:0]
		for _, r := range order {
			if r.NodeID != id {
				kept = append(kept, r)
			}
		}
		s.order[name] = kept
	}
	delete(s.deadRounds, id)
}

func (s *Scheduler) Ordered(target string) []*Result {
	s.mu.RLock()
	list := append([]*Result(nil), s.order[target]...)
	validatedAt := s.validated[target]
	s.mu.RUnlock()
	if len(list) == 0 {
		return nil
	}
	staleAfter := s.conf().StaleAfter.Std()
	if staleAfter <= 0 {
		staleAfter = 30 * time.Minute
	}
	now := time.Now()
	fresh := make([]*Result, 0, len(list))
	old := make([]*Result, 0)
	for _, r := range list {
		// 停用或已从池里消失的节点不再出现在任何目标的通过路径里。
		// 结论会跨重启恢复，不能只靠下一轮探测覆盖。
		if !s.nodeActive(r.NodeID) {
			continue
		}
		// 不能原地改共享的 Result：多个请求会并发调用 Ordered，写 Stale 会数据竞争。
		at := r.At
		if validatedAt.After(at) {
			// 那一轮跳过是用真实流量确认的，从确认时刻起重新计新鲜度。
			at = validatedAt
		}
		cp := *r
		cp.Stale = now.Sub(at) > staleAfter
		if cp.Stale {
			old = append(old, &cp)
		} else {
			fresh = append(fresh, &cp)
		}
	}
	return append(fresh, old...)
}

// Stats 返回目标的结论计数与最近一次运行时间。
func (s *Scheduler) Stats(target string) (total, pass int, last time.Time, errMsg string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, v := range s.results[target] {
		total++
		if v.Pass() {
			pass++
		}
	}
	return total, pass, s.lastRun[target], s.lastErr[target]
}

// Snapshot 汇总所有目标的通过数，供 status 展示。
func (s *Scheduler) Snapshot() map[string]TargetStat {
	s.mu.RLock()
	raw := make(map[string]map[string]*Result, len(s.results))
	last := make(map[string]time.Time, len(s.lastRun))
	for name, m := range s.results {
		raw[name] = m
		last[name] = s.lastRun[name]
	}
	s.mu.RUnlock()

	out := map[string]TargetStat{}
	for name, m := range raw {
		st := TargetStat{Last: last[name]}
		for id, r := range m {
			// 与 Ordered 同一口径：停用/消失的节点不计入目标摘要。
			if !s.nodeActive(id) {
				continue
			}
			st.Total++
			if r.Pass() {
				st.Pass++
			}
		}
		out[name] = st
	}
	return out
}

// TargetStat 是单个目标的运行摘要。
type TargetStat struct {
	Total int       `json:"total"`
	Pass  int       `json:"pass"`
	Last  time.Time `json:"last_run"`
}

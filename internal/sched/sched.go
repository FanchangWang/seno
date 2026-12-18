// Package sched 把周期任务排进一条队列，由单个 goroutine 依次执行。
//
// 为什么不是每个任务自己起 ticker：
//   - 探测之间有依赖。204 存活层决定"哪些节点还活着"，业务目标只该测活着的那批；
//     订阅源拉取决定节点池的输入。各自定时就只能靠启动延迟碰运气。
//   - 几路探测同时跑会一起抢上行，用户正在看的视频必然卡。
//
// 队列保证三件事：
//  1. 同一时刻只有一条任务在跑，天然互斥；
//  2. 优先级数值小的先跑，同优先级按到期时间（再同名）先进先出；
//  3. 周期从"上一次跑完"开始算（fixed delay），不是固定频率 —— 一个
//     10 分钟周期、本身要跑 5 分钟的任务，是 0 分开始、5 分结束、15 分再来。
package sched

import (
	"context"
	"log/slog"
	"sort"
	"sync"
	"time"
)

// 优先级：数值越小越先跑。
const (
	// PriorityManual 是手动触发（点"立即探测"、页面上点重测）。
	// 它插队，且无视 busy / paused：用户点了就该立刻跑。
	PriorityManual = -1
	// PriorityAlive 是 204 存活层：它给出"哪些节点活着"，其它目标都依赖这个结论。
	PriorityAlive = 0
	// PrioritySource 是订阅源拉取：节点池的输入，要排在业务目标之前。
	PrioritySource = 1
	// PriorityTarget 是业务目标（github / x / youtube …）：用上面两级的结论。
	PriorityTarget = 2
)

// tick 是调度器的心跳。到期判断的粒度，不影响任务本身耗时。
const tick = 500 * time.Millisecond

// 触发方式：一条任务是"因为什么"跑起来的，时间轴上单独占一列。
// 前三类是运行中的三种发起方，startup 是目标第一次跑（启动预热、新增目标首轮）。
const (
	// TriggerManual 是用户点出来的：界面上的「立即探测」「重新探测」。
	TriggerManual = "manual"
	// TriggerSchedule 是周期到点的常规轮次。
	TriggerSchedule = "schedule"
	// TriggerAuto 是系统按事件提前的：结论过期、目标配置变更、来源拉到新节点。
	TriggerAuto = "auto"
	// TriggerStartup 是启动后的首轮（含启动预热），或新加目标的第一次探测。
	TriggerStartup = "startup"
)

// Job 是一条周期任务。
type Job struct {
	Name     string
	Priority int
	// Label 是给人看的名字（中文），概览页的时间轴直接显示它。
	// 留空时退回 Name —— 加新任务时可以只在注册处填中文名，前端不用跟着改。
	Label string
	// Delay 是首次执行前的等待（零值表示尽快跑）。
	Delay time.Duration
	// Interval 在每次跑完后调用，得到下一次的间隔。
	// 返回 0 表示按默认（30 分钟）处理。
	Interval func() time.Duration
	Run      func(ctx context.Context)
	// Detail 在跑完后取一段摘要（"通过 12/18"），留空表示没有摘要。
	// 它在队列锁之外调用，可以做自己的加锁读取。
	Detail func() string
	// InitTrigger 是这条任务首轮执行的触发方式（空表示按定时算）。
	// 启动预热、新目标首轮要填 TriggerStartup，其余让调度器自己决定。
	InitTrigger string
}

// historyCap 是执行记录的保留条数。时间轴只看最近几十条，
// 留太多既没用又会让快照变大。
const historyCap = 30

// Record 是一条执行记录。
type Record struct {
	Name     string    `json:"name"`
	Label    string    `json:"label"`
	Priority int       `json:"priority"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended"`
	SpentMs  int64     `json:"spent_ms"`
	NextSec  float64   `json:"next_sec"`
	Trigger  string    `json:"trigger"`
	Detail   string    `json:"detail"`
	Running  bool      `json:"running"`
}

// Queued 是一条还没跑的任务。
type Queued struct {
	Name     string    `json:"name"`
	Label    string    `json:"label"`
	Priority int       `json:"priority"`
	Due      time.Time `json:"due"`
	InSec    float64   `json:"in_sec"`
	Trigger  string    `json:"trigger"`
	Once     bool      `json:"once"`
}

// Snapshot 是队列此刻的样子，概览页的"调度器"卡直接渲染它。
type Snapshot struct {
	Now     time.Time `json:"now"`
	Running *Record   `json:"running"`
	Queued  []Queued  `json:"queued"`
	History []Record  `json:"history"`
}

type entry struct {
	job    Job
	due    time.Time
	urgent bool
	// trigger 是"下一轮"的触发方式，被 Trigger/Kick/Nudge 提前时改写，跑完清空归还给定时。
	trigger string
	once    bool
	running bool
	removed bool
	lastEnd time.Time
	runs    int
}

// Queue 是串行调度器。零值不可用，用 New 构造。
type Queue struct {
	log *slog.Logger

	mu      sync.Mutex
	jobs    map[string]*entry
	busy    func() bool
	paused  func() bool
	running *Record
	history []Record

	wake    chan struct{}
	started bool
}

// New 构造一个空队列。
func New(log *slog.Logger) *Queue {
	if log == nil {
		log = slog.Default()
	}
	return &Queue{log: log, jobs: map[string]*entry{}, wake: make(chan struct{}, 1)}
}

// SetBusy 注入"现在有真实流量在跑"的判断。为真时周期任务整体暂停，
// 但已到期的时间不会被推后 —— 忙完立刻补上，不用再等一个周期。
func (q *Queue) SetBusy(f func() bool) {
	q.mu.Lock()
	q.busy = f
	q.mu.Unlock()
}

// SetPaused 注入"内存降级中"的判断。为真时周期任务暂停，手动触发照常。
func (q *Queue) SetPaused(f func() bool) {
	q.mu.Lock()
	q.paused = f
	q.mu.Unlock()
}

// Add 注册（或更新）一条周期任务。已存在时只换定义，不改到期时间。
func (q *Queue) Add(j Job) {
	now := time.Now()
	q.mu.Lock()
	if e, ok := q.jobs[j.Name]; ok {
		e.job = j
		q.mu.Unlock()
		q.signal()
		return
	}
	due := now
	if j.Delay > 0 {
		due = now.Add(j.Delay)
	}
	q.jobs[j.Name] = &entry{job: j, due: due, trigger: j.InitTrigger}
	q.mu.Unlock()
	q.signal()
}

// Remove 注销一条任务。正在跑的等它跑完再删。
func (q *Queue) Remove(name string) {
	q.mu.Lock()
	if e, ok := q.jobs[name]; ok {
		if e.running {
			e.removed = true
		} else {
			delete(q.jobs, name)
		}
	}
	q.mu.Unlock()
}

// Has 报告任务是否已注册。
func (q *Queue) Has(name string) bool {
	q.mu.Lock()
	_, ok := q.jobs[name]
	q.mu.Unlock()
	return ok
}

// Trigger 把任务提前到"现在"并插队。手动点"立即探测"走这里。
// 它只改到期时间与 urgent 标记，不打断正在跑的那一条 —— 插队是"下一个就是它"。
func (q *Queue) Trigger(name string) bool {
	q.mu.Lock()
	e, ok := q.jobs[name]
	if ok {
		e.due = time.Now()
		e.urgent = true
		e.trigger = TriggerManual
	}
	q.mu.Unlock()
	if ok {
		q.signal()
	}
	return ok
}

// Kick 把任务提前到"现在"并插队，但触发方式记为"自动"而不是"手动"。
// 程序自己发起的重探走这里（结论过期、目标配置变更），用户点"立即探测"走 Trigger。
// 正在跑的那条不碰：它跑完会拿到新结论，不需要再排一轮。
func (q *Queue) Kick(name string) bool {
	q.mu.Lock()
	e, ok := q.jobs[name]
	if ok && !e.running {
		e.due = time.Now()
		e.urgent = true
		if e.trigger != TriggerManual {
			// 用户已经点了手动触发就别把原因改成"自动"。
			e.trigger = TriggerAuto
		}
	}
	q.mu.Unlock()
	if ok {
		q.signal()
	}
	return ok
}

// Nudge 把任务的下一次执行提前到"现在"，但不插队：仍然按优先级排队，
// 也照样让路（有真实流量或内存降级时会等）。
// 和 Trigger 的区别：Trigger 是用户手点、必须立刻跑；Nudge 是"结论该刷新了"的软信号，
// 比如订阅源拉到了新节点 —— 新节点没有存活结论就等于不存在，不能等一个完整周期。
func (q *Queue) Nudge(name string) bool {
	q.mu.Lock()
	e, ok := q.jobs[name]
	// 正在跑的那条不碰：它跑完会按 fixed delay 自己排下一轮。
	if ok && !e.running {
		e.due = time.Now()
		if e.trigger != TriggerManual {
			e.trigger = TriggerAuto
		}
	}
	q.mu.Unlock()
	if ok {
		q.signal()
	}
	return ok
}

// Submit 提交一条一次性任务（插队、忽略 busy）。同名任务已在队列或执行中返回 false。
func (q *Queue) Submit(name string, priority int, run func(ctx context.Context)) bool {
	q.mu.Lock()
	if _, ok := q.jobs[name]; ok {
		q.mu.Unlock()
		return false
	}
	q.jobs[name] = &entry{
		job:    Job{Name: name, Priority: priority, Run: run},
		due:    time.Now(),
		urgent: true,
		once:   true,
	}
	q.mu.Unlock()
	q.signal()
	return true
}

// Next 返回下一条将要执行的周期任务与它的到期时间，供状态展示。
func (q *Queue) Next() (string, time.Time, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var best *entry
	for _, e := range q.jobs {
		if e.running {
			continue
		}
		if best == nil || earlier(e, best) {
			best = e
		}
	}
	if best == nil {
		return "", time.Time{}, false
	}
	return best.job.Name, best.due, true
}

// Running 报告某条任务是否正在执行。
func (q *Queue) Running(name string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	e, ok := q.jobs[name]
	return ok && e.running
}

// Start 起调度循环，直到 ctx 结束。
func (q *Queue) Start(ctx context.Context) {
	q.mu.Lock()
	if q.started {
		q.mu.Unlock()
		return
	}
	q.started = true
	q.mu.Unlock()

	timer := time.NewTimer(tick)
	defer timer.Stop()
	for {
		// 先挑任务：一次只跑一条，跑完立刻再挑（可能还有已到期的）。
		e := q.pickUrgent()
		held := false
		if e == nil {
			// 让路与内存降级只挡周期任务；等待期间不动 due，
			// 条件一解除就立刻补上这一轮。
			held = q.hold()
			if !held {
				e = q.pickDue()
			}
		}
		if e != nil {
			q.run(ctx, e)
			continue
		}

		wait := tick
		if !held {
			// 下一条任务比心跳更早到期时按它等，短周期任务才不会多等半秒。
			if d, ok := q.nextDueIn(); ok && d < wait {
				wait = d
			}
		}
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)

		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		case <-timer.C:
		}
	}
}

// nextDueIn 返回最近的周期任务还有多久到期。
func (q *Queue) nextDueIn() (time.Duration, bool) {
	now := time.Now()
	q.mu.Lock()
	defer q.mu.Unlock()
	best := time.Duration(0)
	found := false
	for _, e := range q.jobs {
		if e.running {
			continue
		}
		if e.urgent {
			return 0, true
		}
		d := e.due.Sub(now)
		if d < 0 {
			d = 0
		}
		if !found || d < best {
			best, found = d, true
		}
	}
	return best, found
}

// hold 报告当前是否应该暂停周期任务。
func (q *Queue) hold() bool {
	q.mu.Lock()
	busy, paused := q.busy, q.paused
	q.mu.Unlock()
	if paused != nil && paused() {
		return true
	}
	if busy != nil && busy() {
		return true
	}
	return false
}

func (q *Queue) pickUrgent() *entry {
	q.mu.Lock()
	defer q.mu.Unlock()
	var best *entry
	for _, e := range q.jobs {
		if e.running || !e.urgent {
			continue
		}
		if best == nil || earlier(e, best) {
			best = e
		}
	}
	return best
}

func (q *Queue) pickDue() *entry {
	now := time.Now()
	q.mu.Lock()
	defer q.mu.Unlock()
	var best *entry
	for _, e := range q.jobs {
		if e.running || e.urgent || e.due.After(now) {
			continue
		}
		if best == nil || earlier(e, best) {
			best = e
		}
	}
	return best
}

// earlier 定义执行顺序：优先级 → 到期时间 → 名字（保证稳定）。
func earlier(a, b *entry) bool {
	if a.job.Priority != b.job.Priority {
		return a.job.Priority < b.job.Priority
	}
	if !a.due.Equal(b.due) {
		return a.due.Before(b.due)
	}
	return a.job.Name < b.job.Name
}

func (q *Queue) run(ctx context.Context, e *entry) {
	start := time.Now()
	q.mu.Lock()
	e.running = true
	job := e.job
	trig := e.trigger
	if trig == "" {
		trig = TriggerSchedule
	}
	rec := &Record{
		Name:     job.Name,
		Label:    labelOf(job),
		Priority: job.Priority,
		Started:  start,
		Trigger:  trig,
		Running:  true,
	}
	e.trigger = ""
	e.urgent = false
	q.running = rec
	q.mu.Unlock()

	job.Run(ctx)
	end := time.Now()

	iv := time.Duration(0)
	if job.Interval != nil {
		iv = job.Interval()
	}
	// 摘要放在锁外取：闭包可能去读探测器的结论表，那有自己的锁。
	detail := ""
	if job.Detail != nil {
		detail = job.Detail()
	}

	q.mu.Lock()
	e.running = false
	e.lastEnd = end
	e.runs++
	drop := e.removed || e.once
	// 跑这一轮的过程中又被 Trigger（用户在手点"立即探测"）时，urgent 会重新变成 true：
	// 这时不能把 due 改到下一个周期，否则这次点击被悄悄吃掉，用户只看到"点了没反应"。
	retriggered := e.urgent
	if !drop && !retriggered {
		if iv <= 0 {
			iv = 30 * time.Minute
		}
		// fixed delay：下一轮从"这一轮跑完"开始算。
		e.due = end.Add(iv)
	}
	if drop && q.jobs[job.Name] == e {
		delete(q.jobs, job.Name)
	}
	rec.Ended = end
	rec.SpentMs = end.Sub(rec.Started).Milliseconds()
	rec.Running = false
	rec.Detail = detail
	if !drop && !retriggered {
		rec.NextSec = iv.Seconds()
	}
	q.running = nil
	q.history = append(q.history, *rec)
	if len(q.history) > historyCap {
		q.history = q.history[len(q.history)-historyCap:]
	}
	q.mu.Unlock()

	if drop {
		q.log.Info("调度任务完成（一次性）", "job", job.Name,
			"priority", job.Priority, "spent_ms", end.Sub(start).Milliseconds())
		return
	}
	q.log.Info("调度任务完成", "job", job.Name,
		"priority", job.Priority,
		"spent_ms", end.Sub(start).Milliseconds(),
		"next_in", iv.String())
}

// labelOf 取任务的显示名：没填中文名时退回 Name。
func labelOf(j Job) string {
	if j.Label != "" {
		return j.Label
	}
	return j.Name
}

// Snapshot 返回队列此刻的样子：正在跑的、排在前面的、最近的执行记录。
// 概览页的"调度器"卡直接渲染这个，不在前端做二次加工。
func (q *Queue) Snapshot() Snapshot {
	now := time.Now()
	q.mu.Lock()
	defer q.mu.Unlock()

	snap := Snapshot{Now: now}
	if q.running != nil {
		rec := *q.running
		rec.SpentMs = now.Sub(rec.Started).Milliseconds()
		rec.Running = true
		snap.Running = &rec
	}

	list := make([]*entry, 0, len(q.jobs))
	for _, e := range q.jobs {
		if e.running {
			continue
		}
		list = append(list, e)
	}
	// 与 scheduler 的挑任务顺序一致：urgent 优先，然后优先级、到期时间、名字。
	sort.Slice(list, func(i, j int) bool {
		if list[i].urgent != list[j].urgent {
			return list[i].urgent
		}
		return earlier(list[i], list[j])
	})
	snap.Queued = make([]Queued, 0, len(list))
	for _, e := range list {
		in := e.due.Sub(now).Seconds()
		if in < 0 {
			in = 0
		}
		snap.Queued = append(snap.Queued, Queued{
			Name:     e.job.Name,
			Label:    labelOf(e.job),
			Priority: e.job.Priority,
			Due:      e.due,
			InSec:    in,
			Trigger:  e.trigger,
			Once:     e.once,
		})
	}

	// 历史按新→旧给前端，省得它在 JS 里 reverse 一次。
	snap.History = make([]Record, 0, len(q.history))
	for i := len(q.history) - 1; i >= 0; i-- {
		snap.History = append(snap.History, q.history[i])
	}
	return snap
}

func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

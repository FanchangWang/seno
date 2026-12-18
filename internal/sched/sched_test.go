package sched

import (
	"context"
	"sync"
	"testing"
	"time"
)

// TestFixedDelayFromFinish 是这一轮最要紧的语义：
// 周期从"上一轮跑完"开始算，不是从"上一轮开始"算。
// 一个 80ms 周期、本身要跑 40ms 的任务，第二轮必须在上轮结束后 ~80ms 才来。
func TestFixedDelayFromFinish(t *testing.T) {
	q := New(nil)

	var mu sync.Mutex
	var starts, ends []time.Time
	q.Add(Job{
		Name:     "a",
		Priority: PriorityTarget,
		Interval: func() time.Duration { return 80 * time.Millisecond },
		Run: func(ctx context.Context) {
			mu.Lock()
			starts = append(starts, time.Now())
			mu.Unlock()
			time.Sleep(40 * time.Millisecond)
			mu.Lock()
			ends = append(ends, time.Now())
			mu.Unlock()
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Start(ctx)
	time.Sleep(320 * time.Millisecond)
	cancel()

	mu.Lock()
	defer mu.Unlock()
	if len(starts) < 2 {
		t.Fatalf("至少应跑两轮，实际 %d 轮", len(starts))
	}
	gap := starts[1].Sub(ends[0])
	if gap < 70*time.Millisecond {
		t.Fatalf("第二轮应在上轮结束后 ~80ms 开始，实际 %v（说明用了固定频率）", gap)
	}
	if gap > 250*time.Millisecond {
		t.Fatalf("第二轮来得太晚（%v），调度器可能没被唤醒", gap)
	}
}

// TestPriorityOrder 验证同一时刻到期的任务按优先级跑，存活层在业务目标之前。
func TestPriorityOrder(t *testing.T) {
	q := New(nil)

	var mu sync.Mutex
	var order []string
	add := func(name string, prio int) {
		q.Add(Job{
			Name:     name,
			Priority: prio,
			Run: func(ctx context.Context) {
				mu.Lock()
				order = append(order, name)
				mu.Unlock()
			},
		})
	}
	// 故意先注册低优先级的：顺序不能取决于注册顺序。
	add("github", PriorityTarget)
	add("ytb", PriorityTarget)
	add("sources", PrioritySource)
	add("default", PriorityAlive)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Start(ctx)
	time.Sleep(200 * time.Millisecond)
	cancel()

	mu.Lock()
	defer mu.Unlock()
	if len(order) < 4 {
		t.Fatalf("四条任务都要跑一遍，实际 %v", order)
	}
	if order[0] != "default" {
		t.Fatalf("存活层应最先跑，实际顺序 %v", order)
	}
	if order[1] != "sources" {
		t.Fatalf("订阅源应在业务目标之前，实际顺序 %v", order)
	}
}

// TestBusyHoldsPeriodicButNotManual：有流量跑时周期任务暂停，
// 手动提交的插队任务照常执行。
func TestBusyHoldsPeriodicButNotManual(t *testing.T) {
	q := New(nil)
	q.SetBusy(func() bool { return true })

	var mu sync.Mutex
	ran := map[string]bool{}
	mark := func(name string) {
		mu.Lock()
		ran[name] = true
		mu.Unlock()
	}
	q.Add(Job{Name: "periodic", Priority: PriorityTarget, Run: func(ctx context.Context) { mark("periodic") }})
	if !q.Submit("manual", PriorityManual, func(ctx context.Context) { mark("manual") }) {
		t.Fatal("插队任务应能提交")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Start(ctx)
	time.Sleep(200 * time.Millisecond)
	cancel()

	mu.Lock()
	defer mu.Unlock()
	if !ran["manual"] {
		t.Fatal("手动任务应无视 busy 立刻执行")
	}
	if ran["periodic"] {
		t.Fatal("有流量时周期任务应让路")
	}
}

// TestSubmitDedup 防止连点：同一轮没跑完前，第二次提交被拒。
func TestSubmitDedup(t *testing.T) {
	q := New(nil)
	started := make(chan struct{})
	release := make(chan struct{})
	if !q.Submit("manual", PriorityManual, func(ctx context.Context) {
		close(started)
		<-release
	}) {
		t.Fatal("首次提交应成功")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Start(ctx)

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("任务没有开始执行")
	}
	if q.Submit("manual", PriorityManual, func(ctx context.Context) {}) {
		t.Fatal("执行中重复提交应被拒绝")
	}
	close(release)
	time.Sleep(100 * time.Millisecond)
	// 一次性任务跑完后应自动出队，可以再提交。
	if !q.Submit("manual", PriorityManual, func(ctx context.Context) {}) {
		t.Fatal("上一轮结束后应允许再次提交")
	}
}

// TestTriggerDuringRunRunsAgain 是"点了立即探测却像没点"的那个 bug：
// 一轮还在跑的时候再点一次，这一轮结束后必须马上再跑一轮，
// 而不是把这次点击并进下一轮（周期一小时的话就是等一小时）。
func TestTriggerDuringRunRunsAgain(t *testing.T) {
	q := New(nil)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var once sync.Once
	q.Add(Job{
		Name:     "probe",
		Priority: PriorityAlive,
		Interval: func() time.Duration { return time.Hour },
		Run: func(ctx context.Context) {
			started <- struct{}{}
			// 第一轮卡住，给测试留出"运行中再点一次"的窗口；之后几轮立刻返回。
			once.Do(func() { <-release })
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Start(ctx)

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("第一轮没有开始")
	}
	if !q.Trigger("probe") {
		t.Fatal("运行中触发应返回 true")
	}
	close(release)

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("运行中触发的这一轮被吃掉了：结束后没有立刻再跑")
	}
}

// TestRemoveStopsJob 验证目标删除后调度任务不再执行。
func TestRemoveStopsJob(t *testing.T) {
	q := New(nil)
	var mu sync.Mutex
	n := 0
	q.Add(Job{
		Name:     "gone",
		Priority: PriorityTarget,
		Interval: func() time.Duration { return 30 * time.Millisecond },
		Run: func(ctx context.Context) {
			mu.Lock()
			n++
			mu.Unlock()
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Start(ctx)
	time.Sleep(100 * time.Millisecond)
	q.Remove("gone")
	mu.Lock()
	before := n
	mu.Unlock()
	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if n != before {
		t.Fatalf("Remove 之后不应再执行（之前 %d，现在 %d）", before, n)
	}
}

// TestTriggerRoles 固定"触发方式"只由真实的发起方决定：
// 程序自己发起的重探（结论过期、配置变更、新节点）走 Kick 记成自动，
// 用户手点的走 Trigger 记成手动；排程到点的周期任务记成定时。
func TestTriggerRoles(t *testing.T) {
	q := New(nil)
	job := func(name string, delay time.Duration, init string) Job {
		return Job{
			Name:        name,
			Priority:    PriorityTarget,
			Delay:       delay,
			Interval:    func() time.Duration { return time.Hour },
			Run:         func(ctx context.Context) {},
			InitTrigger: init,
		}
	}
	q.Add(job("probe", time.Hour, ""))    // 靠 Kick / Trigger 拉起来
	q.Add(job("boot", 0, TriggerStartup)) // 启动首轮
	q.Add(job("tick", 0, ""))             // 到点自然跑

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Start(ctx)

	latest := func(name string) (string, bool) {
		for _, h := range q.Snapshot().History {
			if h.Name == name {
				return h.Trigger, true
			}
		}
		return "", false
	}
	waitRole := func(name, want string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if got, ok := latest(name); ok && got == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		got, _ := latest(name)
		t.Fatalf("%s 的触发方式应为 %q，实际 %q", name, want, got)
	}

	waitRole("tick", TriggerSchedule)
	waitRole("boot", TriggerStartup)

	if !q.Kick("probe") {
		t.Fatal("Kick 应返回 true")
	}
	waitRole("probe", TriggerAuto)

	if !q.Trigger("probe") {
		t.Fatal("Trigger 应返回 true")
	}
	waitRole("probe", TriggerManual)
}

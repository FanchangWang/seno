package app

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/webui"
)

// 启动进度：给引导页的"正在启动"用。
//
// 引导写盘后进程要重新起 listeners，这中间有十几秒空窗（配置检查、打开数据库、
// geo 数据最慢可以占到 20 秒）。没有进度用户只能干等，也分不清"还在启动"
// 和"已经起不来了"。这里把 Run 里几个真实阶段记下来，由 /api/setup/state 回给前端。
type BootStep struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	State  string `json:"state"` // pending / run / ok / warn / fail / skip
	Detail string `json:"detail,omitempty"`
	MS     int64  `json:"ms,omitempty"`
	// ElapsedMS 只给"进行中"的行用：状态点转着，右边实时跳秒，
	// 否则用户看不出这一步是刚起步还是已经卡了两分钟。
	ElapsedMS int64 `json:"elapsed_ms,omitempty"`
}

// BootSnapshot 是 GET /api/setup/state 的 boot 字段。
type BootSnapshot struct {
	Ready     bool       `json:"ready"`
	Failed    string     `json:"failed,omitempty"`
	ElapsedMS int64      `json:"elapsed_ms"`
	Steps     []BootStep `json:"steps"`
}

type bootTracker struct {
	mu     sync.Mutex
	start  time.Time
	began  map[string]time.Time
	steps  []BootStep
	ready  bool
	failed string
}

// boot 是进程级单例：一个进程只有一次启动过程，没必要往下传引用。
var boot = newBootTracker()

func newBootTracker() *bootTracker {
	b := &bootTracker{start: time.Now(), began: map[string]time.Time{}}
	b.steps = []BootStep{
		{Key: "config", Label: "读取配置", State: "pending"},
		{Key: "check", Label: "配置检查", State: "pending"},
		{Key: "runtime", Label: "数据库与节点池", State: "pending"},
		{Key: "geo", Label: "geo 数据", State: "pending"},
		{Key: "proxy", Label: "代理入口", State: "pending"},
		{Key: "pool", Label: "节点池初始化", State: "pending"},
		{Key: "api", Label: "管理面板", State: "pending"},
		{Key: "dns", Label: "DNS 与 TUN", State: "pending"},
		{Key: "ready", Label: "就绪", State: "pending"},
	}
	return b
}

// reset 在引导写盘之后调用：引导阶段可能挂着几分钟，不该算进启动耗时。
func (b *bootTracker) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.start = time.Now()
	b.began = map[string]time.Time{}
	b.ready = false
	b.failed = ""
	for i := range b.steps {
		b.steps[i].State = "pending"
		b.steps[i].Detail = ""
		b.steps[i].MS = 0
	}
}

func (b *bootTracker) set(key, state, detail string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.steps {
		if b.steps[i].Key != key {
			continue
		}
		b.steps[i].State = state
		if detail != "" {
			b.steps[i].Detail = detail
		}
		switch state {
		case "run":
			// 同一行会被反复刷新（"探测 3/16" → "探测 9/16"），开始时间只记第一次：
			// 每次重置的话右侧的"已用"就永远在 0 秒、1 秒之间跳，看不出真跑了多久。
			if _, ok := b.began[key]; !ok {
				b.began[key] = time.Now()
			}
		case "ok", "warn", "fail", "skip":
			if t, ok := b.began[key]; ok {
				b.steps[i].MS = time.Since(t).Milliseconds()
				delete(b.began, key)
			}
		}
		return
	}
}

func (b *bootTracker) finish(detail string) {
	b.set("ready", "ok", detail)
	b.mu.Lock()
	b.ready = true
	b.mu.Unlock()
}

func (b *bootTracker) fail(err error) {
	if err == nil {
		return
	}
	msg := err.Error()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failed = msg
	for i := range b.steps {
		if b.steps[i].Key == "ready" {
			b.steps[i].State = "fail"
			b.steps[i].Detail = msg
			continue
		}
		// 还在「进行中」的那一行也标红：否则进度停在半路、底部又写失败，看着像两回事。
		if b.steps[i].State == "run" {
			b.steps[i].State = "fail"
			b.steps[i].Detail = msg
			if t, ok := b.began[b.steps[i].Key]; ok {
				b.steps[i].MS = time.Since(t).Milliseconds()
				delete(b.began, b.steps[i].Key)
			}
		}
	}
}

func (b *bootTracker) snapshot() BootSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := BootSnapshot{
		Ready:     b.ready,
		Failed:    b.failed,
		ElapsedMS: time.Since(b.start).Milliseconds(),
		Steps:     make([]BootStep, len(b.steps)),
	}
	copy(out.Steps, b.steps)
	now := time.Now()
	for i := range out.Steps {
		if t, ok := b.began[out.Steps[i].Key]; ok {
			out.Steps[i].ElapsedMS = now.Sub(t).Milliseconds()
		}
	}
	return out
}

// bootStatusHandler 是面板端口在正式 API 起来之前挂的页面：回启动进度，顺带把前端发出去。
//
// 现在面板端口由单一的 webService 持有，换 handler 就能切换；正式 API 装配完之后
// 换成 apiSrv.Handler()，监听不中断、地址不变。
func bootStatusHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/setup/state", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			// 引导早就写完了，这里只是面板端口上的进度探针：报 needs_setup=true
			// 是为了让前端别把"探针"当成正式面板。
			"needs_setup": true,
			// 但页面该显示"正在启动"还是"引导表单"得靠这个区分：
			// 引导没提交时没有 booting，提交后就一直有。
			"booting": true,
			"boot":    boot.snapshot(),
		})
	})
	mux.Handle("/", webui.Handler())
	return mux
}

// probeAddr 把监听地址换成能拨的地址：0.0.0.0 / :: / 空主机一律拨回环。
func probeAddr(addr string) string {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// waitListen 反复拨端口直到通或超时。用它代替"起了 goroutine 就当成功"：
// 端口被占时 Serve 会立刻返回错误，而这一步的状态必须是真实的。
func waitListen(ctx context.Context, addr string, limit time.Duration) bool {
	target := probeAddr(addr)
	if target == "" {
		return false
	}
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		default:
		}
		conn, err := net.DialTimeout("tcp", target, 300*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return true
		}
		time.Sleep(120 * time.Millisecond)
	}
	return false
}

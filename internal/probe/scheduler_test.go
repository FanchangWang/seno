package probe

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/rule"
	"github.com/FanchangWang/seno/internal/store"
)

// socks5WithPorts 是只允许连指定目标端口的 SOCKS5 服务，用来模拟
// "有些节点能到某个目标、有些到不了"。
func socks5WithPorts(t *testing.T, allow map[int]bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				head := make([]byte, 2)
				if _, err := io.ReadFull(br, head); err != nil {
					return
				}
				io.ReadFull(br, make([]byte, int(head[1])))
				c.Write([]byte{0x05, 0x00})

				req := make([]byte, 4)
				if _, err := io.ReadFull(br, req); err != nil {
					return
				}
				var host string
				switch req[3] {
				case 0x01:
					b := make([]byte, 4)
					io.ReadFull(br, b)
					host = net.IP(b).String()
				case 0x03:
					l := make([]byte, 1)
					io.ReadFull(br, l)
					b := make([]byte, int(l[0]))
					io.ReadFull(br, b)
					host = string(b)
				default:
					return
				}
				p := make([]byte, 2)
				io.ReadFull(br, p)
				port := int(binary.BigEndian.Uint16(p))
				if !allow[port] {
					c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				up, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
				if err != nil {
					c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				c.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
				go io.Copy(up, br)
				io.Copy(c, up)
			}()
		}
	}()
	return ln.Addr().String()
}

func okServer(t *testing.T) (string, int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	_, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return srv.URL, port
}

func socks5NodeOf(addr string) model.Node {
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)
	n := model.Node{Protocol: model.ProtoSOCKS5, Server: host, Port: port, Source: "manual"}
	n.Normalize()
	n.ComputeID()
	return n
}

func writeF(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func buildSched(t *testing.T, nodes []model.Node, targetsYAML string) *Scheduler {
	t.Helper()
	targets := buildTargets(t, targetsYAML)
	return newSched(t, nodes, func() map[string]*rule.Target { return targets })
}

// newSched 用可变的 targets 函数构造调度器，供热更新类测试使用。
func newSched(t *testing.T, nodes []model.Node, targets func() map[string]*rule.Target) *Scheduler {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p, err := pool.Open(filepath.Join(t.TempDir(), "nodes"), st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Apply(context.Background(), nodes, "manual", "keep", nil); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Probe.MaxPathsPerTarget = 8
	cfg.Probe.Concurrency = 4
	cfg.Probe.Timeout = config.Duration(5 * time.Second)
	dialer := netx.NewDialer(netx.NewBypass(config.TUN{}), 3*time.Second)
	return NewScheduler(dialer, p, st, cfg.Probe, targets, slog.Default())
}

func buildTargets(t *testing.T, targetsYAML string) map[string]*rule.Target {
	t.Helper()
	dir := t.TempDir()
	writeF(t, filepath.Join(dir, "rules.yaml"),
		"version: 1\nrules:\n  - { name: final, match: { type: final }, action: any }\n")
	writeF(t, filepath.Join(dir, "targets.yaml"), targetsYAML)
	writeF(t, filepath.Join(dir, "rulesets.yaml"), "version: 1\n")
	engine, err := rule.New(rule.Options{
		RulesPath:    filepath.Join(dir, "rules.yaml"),
		TargetsPath:  filepath.Join(dir, "targets.yaml"),
		RuleSetsPath: filepath.Join(dir, "rulesets.yaml"),
		DataDir:      dir,
		Log:          slog.Default(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	return engine.Targets()
}

// TestTargetsAreIndependent 覆盖需求 8.1：结论以"目标 + 路径"为单位，
// 同一路径在目标 B 上失败不影响它在目标 A 上的结论。
func TestTargetsAreIndependent(t *testing.T) {
	urlA, portA := okServer(t)
	urlB, portB := okServer(t)

	all := socks5WithPorts(t, map[int]bool{portA: true, portB: true})
	onlyA := socks5WithPorts(t, map[int]bool{portA: true})
	na, nb := socks5NodeOf(all), socks5NodeOf(onlyA)

	s := buildSched(t, []model.Node{na, nb}, fmt.Sprintf(`version: 1
targets:
  - name: default
    builtin: true
    url: %q
    expect_status: 2xx
  - name: strict
    url: %q
    expect_status: 2xx
`, urlA, urlB))

	if n := s.RunOnce(context.Background(), "default"); n != 2 {
		t.Fatalf("default 应探测 2 条路径, 实际 %d", n)
	}
	if n := s.RunOnce(context.Background(), "strict"); n != 2 {
		t.Fatalf("strict 应探测 2 条路径, 实际 %d", n)
	}

	if r := s.Result("default", nb.ID); r == nil || !r.Pass() {
		t.Fatalf("nb 在 default 上应通过, 实际 %+v", r)
	}
	if r := s.Result("strict", nb.ID); r == nil || r.Pass() {
		t.Fatalf("nb 在 strict 上应失败, 实际 %+v", r)
	}
	if r := s.Result("strict", na.ID); r == nil || !r.Pass() {
		t.Fatalf("na 在 strict 上应通过, 实际 %+v", r)
	}

	ord := s.Ordered("strict")
	if len(ord) != 1 || ord[0].NodeID != na.ID {
		t.Fatalf("strict 只应选出 na, 实际 %v", ord)
	}
	if ord := s.Ordered("default"); len(ord) != 2 {
		t.Fatalf("default 应选出 2 条, 实际 %d", len(ord))
	}
}

// TestDisabledNodeHiddenFromResults 验证停用节点后，即使下一轮探测还没跑，
// Ordered 与 Snapshot 也立刻不再返回它（目标页"通过的路径"残留的回归测试）。
func TestDisabledNodeHiddenFromResults(t *testing.T) {
	url, port := okServer(t)
	up := socks5WithPorts(t, map[int]bool{port: true})
	n := socks5NodeOf(up)
	s := buildSched(t, []model.Node{n}, fmt.Sprintf(`version: 1
targets:
  - name: default
    builtin: true
    url: %q
    expect_status: 2xx
`, url))

	if got := s.RunOnce(context.Background(), "default"); got != 1 {
		t.Fatalf("应探测 1 条路径，实际 %d", got)
	}
	if len(s.Ordered("default")) != 1 {
		t.Fatal("停用前应在通过列表中")
	}
	if err := s.pool.SetEnabled(context.Background(), n.ID, false); err != nil {
		t.Fatal(err)
	}

	if ord := s.Ordered("default"); len(ord) != 0 {
		t.Fatalf("停用后 Ordered 不应再返回该节点，实际 %d 条", len(ord))
	}
	st := s.Snapshot()["default"]
	if st.Pass != 0 || st.Total != 0 {
		t.Fatalf("停用后目标摘要应清零，实际 %+v", st)
	}
}

// TestRemoveNodeClearsResults 验证停用/删除时内存结论、排序与判死计数被同步清掉。
func TestRemoveNodeClearsResults(t *testing.T) {
	n := socks5NodeOf("127.0.0.1:1")
	tg := buildTargets(t, `version: 1
targets:
  - name: default
    builtin: true
    url: http://127.0.0.1:1/
`)
	s := newSched(t, []model.Node{n}, func() map[string]*rule.Target { return tg })

	now := time.Now()
	s.mu.Lock()
	s.results["default"] = map[string]*Result{
		n.ID: {NodeID: n.ID, Target: "default", Status: Pass, At: now},
	}
	s.order["default"] = []*Result{
		{NodeID: n.ID, Target: "default", Status: Pass, At: now},
	}
	s.deadRounds[n.ID] = 2
	s.mu.Unlock()

	s.RemoveNode(n.ID)

	if r := s.Result("default", n.ID); r != nil {
		t.Fatalf("结论应被删除，仍有 %+v", r)
	}
	if len(s.Ordered("default")) != 0 {
		t.Fatal("排序应被清空")
	}
	s.mu.RLock()
	_, dead := s.deadRounds[n.ID]
	s.mu.RUnlock()
	if dead {
		t.Fatal("判死计数应被删除")
	}
}

// TestSelectNodesKeepsOwnHistory 固定住候选集的一条边界：
// 业务目标自己的上一轮通过结论，不能因为 default 这轮抖动（超时/被站点风控）
// 就被摘出候选，否则面板上会突然少掉一个"明明能用"的节点。
func TestSelectNodesKeepsOwnHistory(t *testing.T) {
	tg := buildTargets(t, `version: 1
targets:
  - name: default
    builtin: true
    url: http://127.0.0.1:1/
  - name: xage
    url: http://127.0.0.1:1/
`)
	na := socks5NodeOf("127.0.0.1:1")
	nb := socks5NodeOf("127.0.0.1:2")
	s := newSched(t, []model.Node{na, nb}, func() map[string]*rule.Target { return tg })

	now := time.Now()
	s.mu.Lock()
	// default 只有 na 活着；nb 在 default 上超时（模拟 mieru 这条 9~10s 的线路）。
	s.results["default"] = map[string]*Result{
		na.ID: {NodeID: na.ID, Target: "default", Status: Pass, At: now},
		nb.ID: {NodeID: nb.ID, Target: "default", Status: Timeout, At: now},
	}
	// nb 在 xage 上上一轮是通过的。
	s.results["xage"] = map[string]*Result{
		nb.ID: {NodeID: nb.ID, Target: "xage", Status: Pass, At: now},
	}
	s.mu.Unlock()

	ids := map[string]bool{}
	first, rest := s.selectNodes(tg["xage"])
	for _, n := range append(append([]*model.Node{}, first...), rest...) {
		ids[n.ID] = true
	}
	if !ids[na.ID] || !ids[nb.ID] {
		t.Fatalf("xage 候选应同时包含 default 通过的 na 与本目标通过过的 nb，实际 %v", ids)
	}

	// 反过来：本目标上一轮也没通过，就不该再被反复探测。
	s.mu.Lock()
	s.results["xage"][nb.ID] = &Result{NodeID: nb.ID, Target: "xage", Status: Timeout, At: now}
	s.mu.Unlock()
	ids = map[string]bool{}
	first, rest = s.selectNodes(tg["xage"])
	for _, n := range append(append([]*model.Node{}, first...), rest...) {
		ids[n.ID] = true
	}
	if ids[nb.ID] {
		t.Fatalf("nb 在两个目标上都没通过时不该进候选，实际 %v", ids)
	}
}

// TestContentMode 覆盖需求 8.2 的内容判定：不看状态码，只做正文判定，
// 且判定前先过"正文长度 ≥ 判断文本长度"的门槛。
func TestContentMode(t *testing.T) {
	node := socks5NodeOf(socks5AllowAll(t))

	cases := []struct {
		name       string
		code       int
		body       string
		yaml       string
		wantStatus string
	}{
		{
			// 正文命中是"通过"的充分条件之一，但状态码仍然要过：
			// 想让 403 也算通过，就在目标上写 expect_status: [403]。
			name: "非2xx但正文有标记也算通过", code: 403, body: "OK-MARKER here",
			yaml:       "expect_status: [403]\n    checks:\n      - { type: body, value: \"OK-MARKER\" }\n",
			wantStatus: Pass,
		},
		{
			name: "200 但正文命中黑名单", code: 200, body: "Access BLOCKED by policy",
			yaml:       "checks:\n      - { type: body, value: \"BLOCKED\", not: true }\n",
			wantStatus: ContentBlocked,
		},
		{
			name: "正文太短不足以判定", code: 200, body: "",
			yaml:       "checks:\n      - { type: body, value: \"BLOCKED\" }\n",
			wantStatus: ContentBlocked,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.code)
				io.WriteString(w, c.body)
			}))
			defer srv.Close()
			tg := buildTargets(t, fmt.Sprintf("version: 1\ntargets:\n  - name: default\n    builtin: true\n    url: %q\n    expect_status: 2xx\n  - name: c\n    url: %q\n    %s", srv.URL, srv.URL, c.yaml))
			runner := NewRunner(netx.NewDialer(netx.NewBypass(config.TUN{}), 3*time.Second), slog.Default(), 1<<20, 0)
			res := runner.Probe(context.Background(), tg["c"], &node)
			if res.Status != c.wantStatus {
				t.Fatalf("期望 %s, 实际 %s (%s)", c.wantStatus, res.Status, res.Err)
			}
		})
	}
}

// socks5AllowAll 是全放行的 SOCKS5，供内容判定测试使用。
func socks5AllowAll(t *testing.T) string {
	return socks5WithPorts(t, allowAllPorts())
}

func allowAllPorts() map[int]bool {
	m := map[int]bool{}
	for i := 1; i < 65536; i++ {
		m[i] = true
	}
	return m
}

// TestEmptyRoundKeepsPrevious 覆盖"单轮全失败不要让代理瞬间全断"：
// 整轮无通过时沿用上一轮结论，连续 emptyKeepRounds 轮才清空。
func TestEmptyRoundKeepsPrevious(t *testing.T) {
	var code atomic.Int32
	code.Store(http.StatusNoContent)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(code.Load()))
	}))
	defer srv.Close()

	node := socks5NodeOf(socks5AllowAll(t))
	s := buildSched(t, []model.Node{node}, fmt.Sprintf(`version: 1
targets:
  - name: default
    builtin: true
    url: %q
    expect_status: 2xx
`, srv.URL))

	s.RunOnce(context.Background(), "default")
	if ord := s.Ordered("default"); len(ord) != 1 {
		t.Fatalf("首轮应通过 1 条, 实际 %d", len(ord))
	}

	code.Store(http.StatusServiceUnavailable)
	for i := 1; i < emptyKeepRounds; i++ {
		s.RunOnce(context.Background(), "default")
		if ord := s.Ordered("default"); len(ord) != 1 {
			t.Fatalf("第 %d 轮全失败时应沿用上一轮结论, 实际 %d 条", i, len(ord))
		}
	}
	s.RunOnce(context.Background(), "default")
	if ord := s.Ordered("default"); len(ord) != 0 {
		t.Fatalf("连续 %d 轮全失败后应清空, 实际 %d 条", emptyKeepRounds, len(ord))
	}
}

// TestAllPathsDeadYieldsEmpty 覆盖需求 8.5：目标全打挂时集合为空，
// 不能借用别的目标的结论。
func TestAllPathsDeadYieldsEmpty(t *testing.T) {
	urlA, portA := okServer(t)
	_, portGone := okServer(t)

	// 起一个服务再立刻关掉，得到"连接被拒"的地址。
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.Start()
	dead := srv.URL
	srv.Close()

	all := socks5WithPorts(t, map[int]bool{portA: true, portGone: true})
	na := socks5NodeOf(all)

	s := buildSched(t, []model.Node{na}, fmt.Sprintf(`version: 1
targets:
  - name: default
    builtin: true
    url: %q
    expect_status: 2xx
  - name: dead
    url: %q
    expect_status: 2xx
`, urlA, dead))

	s.RunOnce(context.Background(), "default")
	s.RunOnce(context.Background(), "dead")

	if ord := s.Ordered("default"); len(ord) != 1 {
		t.Fatalf("default 应有 1 条, 实际 %d", len(ord))
	}
	if ord := s.Ordered("dead"); len(ord) != 0 {
		t.Fatalf("dead 目标应无候选, 实际 %v", ord)
	}
	if r := s.Result("dead", na.ID); r == nil || r.Pass() {
		t.Fatalf("dead 上应为失败结论, 实际 %+v", r)
	}
}

// TestRestoreKeepsRecentResults 覆盖"重启继承上次结论"：stale_after 以内的
// 结果按通过/失败原样恢复，更旧的记录被丢弃（交给首轮探测重新判定）。
func TestRestoreKeepsRecentResults(t *testing.T) {
	urlA, portA := okServer(t)
	all := socks5WithPorts(t, map[int]bool{portA: true})
	node := socks5NodeOf(all)

	s := buildSched(t, []model.Node{node}, fmt.Sprintf(`version: 1
targets:
  - name: default
    builtin: true
    url: %q
    expect_status: 2xx
`, urlA))

	now := time.Now().Unix()
	ctx := context.Background()
	if err := s.store.AddProbeResult(ctx, store.ProbeRow{
		Target: "default", Path: "node:" + node.ID, TS: now - 60, Status: Pass,
		HTTPCode: 200, TTFB: 42, Elapsed: 60,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.AddProbeResult(ctx, store.ProbeRow{
		Target: "default", Path: "node:stale-node", TS: now - 7200, Status: Pass,
		HTTPCode: 200, TTFB: 10, Elapsed: 12,
	}); err != nil {
		t.Fatal(err)
	}

	n, err := s.Restore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("只应恢复 stale_after 以内的 1 条, 实际 %d", n)
	}
	if r := s.Result("default", node.ID); r == nil || !r.Pass() || r.TTFB != 42 {
		t.Fatalf("恢复的结论不对: %+v", r)
	}
	if r := s.Result("default", "stale-node"); r != nil {
		t.Fatalf("过期结论不该恢复: %+v", r)
	}
	if ord := s.Ordered("default"); len(ord) != 1 || ord[0].NodeID != node.ID {
		t.Fatalf("恢复后应有一条可用路径, 实际 %v", ord)
	}

	// 恢复后立刻重跑一轮，结论仍应正常：新结论覆盖旧结论。
	if got := s.RunOnce(ctx, "default"); got != 1 {
		t.Fatalf("重跑应探测 1 条, 实际 %d", got)
	}

	// ForceRescan 清空内存结论并触发所有目标。
	s.ForceRescan()
	if r := s.Result("default", node.ID); r != nil {
		t.Fatalf("ForceRescan 后不该还有结论: %+v", r)
	}
}

// TestReconcileStartsNewTargetLoop 覆盖"保存新目标后立刻开始探测"：
// 目标表热更新后，Reconcile 必须给新目标拉起循环，否则新目标永远没有结论。
func TestReconcileStartsNewTargetLoop(t *testing.T) {
	base := buildTargets(t, `version: 1
targets:
  - name: default
    builtin: true
    url: http://127.0.0.1:1/
    interval: 10m
`)
	var mu sync.Mutex
	cur := map[string]*rule.Target{}
	for k, v := range base {
		cur[k] = v
	}
	snapshot := func() map[string]*rule.Target {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]*rule.Target, len(cur))
		for k, v := range cur {
			out[k] = v
		}
		return out
	}
	s := newSched(t, nil, snapshot)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)

	// 模拟规则热保存：新增一个目标后对账。
	tpl := base["default"]
	extra := *tpl
	extra.Name = "extra"
	mu.Lock()
	cur["extra"] = &extra
	mu.Unlock()
	s.Reconcile()

	s.mu.Lock()
	started := s.loops["extra"]
	s.mu.Unlock()
	if !started {
		t.Fatal("Reconcile 没有为新目标拉起探测循环")
	}
}

func TestForceRescanTargetOnlyClearsItself(t *testing.T) {
	tg := buildTargets(t, `version: 1
targets:
  - name: default
    builtin: true
    url: http://127.0.0.1:1/
  - name: other
    url: http://127.0.0.1:1/
`)
	s := newSched(t, nil, func() map[string]*rule.Target { return tg })
	now := time.Now()
	s.mu.Lock()
	s.results["default"] = map[string]*Result{"n1": {NodeID: "n1", Target: "default", At: now}}
	s.results["other"] = map[string]*Result{"n1": {NodeID: "n1", Target: "other", At: now}}
	s.lastRun["default"] = now
	s.lastRun["other"] = now
	s.mu.Unlock()

	if !s.ForceRescanTarget("other") {
		t.Fatal("目标存在时应返回 true")
	}
	s.mu.RLock()
	_, hasDefault := s.results["default"]["n1"]
	_, hasOther := s.results["other"]["n1"]
	_, defRun := s.lastRun["default"]
	s.mu.RUnlock()
	if !hasDefault {
		t.Fatal("default 的结论不应被其它目标的重探清掉")
	}
	if hasOther {
		t.Fatal("被重探的目标结论应被清空")
	}
	if !defRun {
		t.Fatal("default 的 last_run 不应被清掉")
	}
	if s.ForceRescanTarget("missing") {
		t.Fatal("不存在的目标应返回 false")
	}
}

func TestChangedTargetsOnlyReportsEdited(t *testing.T) {
	tg := buildTargets(t, `version: 1
targets:
  - name: default
    builtin: true
    url: http://127.0.0.1:1/
  - name: gemini
    url: http://127.0.0.1:1/
`)
	s := newSched(t, nil, func() map[string]*rule.Target { return tg })
	if got := s.changedTargets(tg); len(got) != 0 {
		t.Fatalf("首次建立的基线不应触发重探，得到 %v", got)
	}
	// 只改 gemini 的判定条件（模拟在页面上编辑路径档位/URL）。
	edited := *tg["gemini"]
	edited.URL = "https://gemini.google.com/"
	edited.Interval = config.Duration(3 * time.Hour)
	tg2 := map[string]*rule.Target{"default": tg["default"], "gemini": &edited}
	got := s.changedTargets(tg2)
	if len(got) != 1 || got[0] != "gemini" {
		t.Fatalf("应只报告 gemini，得到 %v", got)
	}
	if again := s.changedTargets(tg2); len(again) != 0 {
		t.Fatalf("同样的配置再保存不应重复触发，得到 %v", again)
	}
}

// TestDeniedSeparatesBlockedFromFlaky 固化"业务级拒绝"与"这次没连通"的边界：
// 前者必须从选路候选里剔除，后者交给熔断兜底。
func TestDeniedSeparatesBlockedFromFlaky(t *testing.T) {
	tg := buildTargets(t, `version: 1
targets:
  - name: default
    builtin: true
    url: http://127.0.0.1:1/
  - name: xage
    url: http://127.0.0.1:1/
`)
	s := newSched(t, nil, func() map[string]*rule.Target { return tg })
	now := time.Now()
	s.mu.Lock()
	s.results["xage"] = map[string]*Result{
		"us":   {NodeID: "us", Target: "xage", Status: Pass, At: now},
		"fr":   {NodeID: "fr", Target: "xage", Status: RegionBlocked, At: now},
		"age":  {NodeID: "age", Target: "xage", Status: ContentBlocked, At: now},
		"gone": {NodeID: "gone", Target: "xage", Status: ConnError, At: now},
		"slow": {NodeID: "slow", Target: "xage", Status: Timeout, At: now},
	}
	s.mu.Unlock()

	got := s.Denied("xage")
	for _, id := range []string{"fr", "age"} {
		if !got[id] {
			t.Fatalf("%s 被目标明确拒绝，应进 Denied，得到 %v", id, got)
		}
	}
	for _, id := range []string{"us", "gone", "slow"} {
		if got[id] {
			t.Fatalf("%s 不属于业务级拒绝，不该进 Denied，得到 %v", id, got)
		}
	}
	if d := s.Denied("default"); d != nil {
		t.Fatalf("没有结论的目标应返回 nil，得到 %v", d)
	}
}

// TestSkipRoundRefreshesFreshness 是"时间轴上刷出一串 0ms 手动探测"的回归测试：
// 结论超过 stale_after 后被查候选判为过期，运行时就会踢一轮重探；这一轮如果因为
// "够用跳过"什么都不刷新，结论就永远过期，每来一个连接就再踢一次 —— 死循环。
// 跳过这一轮本身是用真实流量确认的，必须把新鲜度从跳过时刻重新算。
func TestSkipRoundRefreshesFreshness(t *testing.T) {
	tg := buildTargets(t, `version: 1
targets:
  - name: default
    builtin: true
    url: http://127.0.0.1:1/
  - name: gh
    url: http://127.0.0.1:1/
    min_healthy: 1
`)
	n := socks5NodeOf("127.0.0.1:1")
	s := newSched(t, []model.Node{n}, func() map[string]*rule.Target { return tg })

	old := time.Now().Add(-2 * time.Hour)
	s.mu.Lock()
	r := &Result{Target: "gh", NodeID: n.ID, Status: Pass, At: old}
	s.results["gh"] = map[string]*Result{n.ID: r}
	s.order["gh"] = []*Result{r}
	s.mu.Unlock()
	s.SetRecentlyUsed(func(time.Duration) map[string]bool { return map[string]bool{n.ID: true} })

	if ord := s.Ordered("gh"); len(ord) != 1 || !ord[0].Stale {
		t.Fatalf("跑轮之前超过 stale_after 的结论应标为过期, 实际 %+v", ord)
	}
	s.runCycle(context.Background(), "gh")
	if ord := s.Ordered("gh"); len(ord) != 1 || ord[0].Stale {
		t.Fatalf("够用跳过后结论应重新算新鲜, 实际 %+v", ord)
	}
	s.mu.RLock()
	last := s.lastRun["gh"]
	s.mu.RUnlock()
	if time.Since(last) > time.Minute {
		t.Fatalf("跳过这一轮也应刷新 lastRun, 实际 %v", last)
	}
}

// 节点来源页的后端：把 sources/sources.yaml 与实际拉取结果暴露给 Web UI。
//
// 阶段六新增。页面本身是只读的（来源的增删改等做订阅源功能时再做），
// 但允许手动刷新一次——排查"节点怎么突然变少了"时，等 6 小时的定时器不现实。
package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/collector"
	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/sched"
	"github.com/FanchangWang/seno/internal/source"
	"log/slog"
)

// manualID 是"手动添加的节点"那条来源的固定 id。它是一条 type=local 的来源，
// 正文就是 config/sources/manual.txt，一行一个 URI。
const manualID = "manual"

// sourceManager 持有运行中进程的来源状态。
type sourceManager struct {
	path   string
	root   string // 配置根目录（config/），local 来源的相对路径以它为准
	tmpDir string
	pool   *pool.Pool
	log    *slog.Logger

	// direct 是"绕过内置代理"用的拨号器（带 TUN 绕行标记，从物理网卡出去）。
	// 为 nil 时（Windows 无 TUN、单测）勾了直连也只能退回普通链路。
	direct func(ctx context.Context, network, addr string) (net.Conn, error)
	// directClient 是勾了直连的来源复用的 HTTP 客户端。复用一个而不是每次新建，
	// 是为了让 TCP/TLS 连接到同一主机时能复用，不给对端多刷一轮握手。
	directClient *http.Client

	mu   sync.Mutex
	last map[string]source.State
	q    *sched.Queue // 非空时，来源的增删改会重挂周期任务
	// onAdd 在"这一轮拉到了新节点"时回调，用来把存活探测提前。
	// 新节点没有 204 结论就等于不存在，不提前就白等一个完整周期。
	onAdd func(int)
	// mounted 是已经挂到调度器上的任务名，resync 靠它找出"配置里已经删掉"的。
	mounted map[string]bool
}

// tmpDir 是压缩包的解压目录。单文件分发下 cwd 是二进制所在目录，不能拿相对路径 "tmp"
// 直接写——那会散落到任意启动位置，所以由调用方传入配置根下的路径。
//
// direct 传 nil 表示这条机器上没有可用的直连绕行（例如 Windows 没 TUN）。
func newSourceManager(path, tmpDir string, p *pool.Pool, log *slog.Logger,
	direct func(ctx context.Context, network, addr string) (net.Conn, error)) *sourceManager {
	m := &sourceManager{
		path: path, root: filepath.Dir(filepath.Dir(path)), tmpDir: tmpDir,
		pool: p, log: log, last: map[string]source.State{}, mounted: map[string]bool{},
		direct: direct,
	}
	if direct != nil {
		m.directClient = &http.Client{
			Timeout: 120 * time.Second,
			Transport: &http.Transport{
				DialContext:           direct,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 45 * time.Second,
				ForceAttemptHTTP2:     true,
				MaxIdleConns:          4,
				IdleConnTimeout:       30 * time.Second,
			},
		}
	}
	return m
}

// List 返回全部来源（配置 + 上次刷新结果）。配置文件缺失时返回空列表而不是错误：
// 单文件分发下很多人不配订阅源，页面不该因此红一片。
func (m *sourceManager) List() []source.State {
	f, err := source.Load(m.path)
	if err != nil {
		return []source.State{}
	}
	out := make([]source.State, 0, len(f.Sources))
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range f.Sources {
		st := source.State{
			ID: s.ID, Type: s.Type, URL: s.URL, Path: s.Path,
			Interval: humanInterval(s.Interval.Std()), OnMissing: s.OnMissing, Enabled: s.Enabled,
			Direct: s.Direct,
		}
		if prev, ok := m.last[s.ID]; ok {
			st.LastRun, st.LastMsg, st.LastOK, st.Nodes = prev.LastRun, prev.LastMsg, prev.LastOK, prev.Nodes
			st.LastOKAt, st.LastErr = prev.LastOKAt, prev.LastErr
		}
		out = append(out, st)
	}
	return out
}

// seed 用节点池里已经存着的节点，回填各来源"手里有多少节点"。
//
// 来源状态只活在内存里，重启后第一次拉取要排在存活探测后面（实测一分钟上下），
// 这段时间池里明明有 22 个节点，页面却写着"失败 / 0 个节点"——和"拉取失败"完全是两件事。
// 这里只补数量，成功标记与成功时间一概不补：那两样是"这一轮真的拉到过"的证据，
// 回填它们等于替进程编一次成功。
func (m *sourceManager) seed() {
	f, err := source.Load(m.path)
	if err != nil {
		// 读不到配置就什么都不补，页面照旧等第一轮拉取。
		return
	}
	count := map[string]int{}
	for _, n := range m.pool.List() {
		if n.Status == "orphan" {
			continue
		}
		count[n.Source]++
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range f.Sources {
		if _, ok := m.last[s.ID]; ok {
			continue
		}
		if n := count[s.ID]; n > 0 {
			m.last[s.ID] = source.State{ID: s.ID, Type: s.Type, Direct: s.Direct, Nodes: n}
		}
	}
}

// clientFor 返回这条来源该用的 HTTP 客户端。
//
// 不勾直连就用系统默认链路：请求被 TUN 抓走、按内置规则分流（国内直连、境外走代理），
// 和这台机器上其它流量一个口径。勾了直连则换成打了绕行标记的连接，从物理网卡直接出去，
// 不进 TUN、也不落规则——这条路径下域名走系统 DNS 解析。
func (m *sourceManager) clientFor(s source.Source) *http.Client {
	if s.Direct && m.directClient != nil {
		return m.directClient
	}
	return &http.Client{Timeout: 120 * time.Second}
}

// Refresh 立刻拉取一个来源并合并进节点池，返回一句人话结果。
// id 为空表示刷新全部启用的来源。
func (m *sourceManager) Refresh(ctx context.Context, id string) (string, error) {
	f, err := source.Load(m.path)
	if err != nil {
		return "", fmt.Errorf("读取来源配置失败: %w", err)
	}
	ran, added := 0, 0
	for _, s := range f.Sources {
		if id != "" && s.ID != id {
			continue
		}
		if id == "" && !s.Enabled {
			continue
		}
		ran++
		start := time.Now()
		s = m.resolveLocal(s)
		res, ferr := source.Fetch(ctx, s, m.tmpDir, m.clientFor(s))
		runAt := time.Now()
		// 状态从上一轮继承：失败时只写 LastErr，把 LastOK / Nodes / LastOKAt 留着，
		// 页面看到的才是"数据还在，只是这轮没更新"，而不是"节点全没了"。
		st := source.State{ID: s.ID, Type: s.Type, Direct: s.Direct, LastRun: &runAt}
		if prev, ok := m.load(s.ID); ok {
			st.LastOK, st.Nodes, st.LastOKAt = prev.LastOK, prev.Nodes, prev.LastOKAt
		}
		if ferr != nil {
			st.LastErr = ferr.Error()
			st.LastMsg = "拉取失败: " + ferr.Error()
			m.set(st)
			m.log.Error("来源拉取失败", "source", s.ID, "err", ferr)
			continue
		}
		if len(res.Nodes) == 0 {
			st.LastErr = "解析出 0 个节点"
			st.LastMsg = "解析出 0 个节点，已保留旧数据"
			m.set(st)
			m.log.Warn("来源解析出 0 个节点", "source", s.ID, "files", res.Files)
			continue
		}
		sum, aerr := m.pool.Apply(ctx, res.Nodes, s.ID, s.OnMissing, res.Skipped)
		if aerr != nil {
			st.LastErr = aerr.Error()
			st.LastMsg = "合并失败: " + aerr.Error()
			m.set(st)
			m.log.Error("来源合并失败", "source", s.ID, "err", aerr)
			continue
		}
		added += sum.Added
		st.Nodes, st.LastOK, st.LastOKAt = len(res.Nodes), true, &runAt
		st.LastErr = ""
		st.LastMsg = fmt.Sprintf("%s，耗时 %s", sum.String(), time.Since(start).Round(time.Millisecond))
		m.set(st)
		m.log.Info("来源刷新完成", "source", s.ID, "nodes", len(res.Nodes), "新增", sum.Added)
	}
	if ran == 0 {
		return "", fmt.Errorf("没有匹配的来源")
	}
	if added > 0 {
		m.mu.Lock()
		hook := m.onAdd
		m.mu.Unlock()
		if hook != nil {
			hook(added)
		}
	}
	return fmt.Sprintf("已刷新 %d 个来源，新增 %d 个节点", ran, added), nil
}

// SetOnNodesAdded 注册"拉到新节点"的回调。启动时注入一次，之后只在 Refresh 里调用。
func (m *sourceManager) SetOnNodesAdded(f func(int)) {
	m.mu.Lock()
	m.onAdd = f
	m.mu.Unlock()
}

// humanInterval 把 6h0m0s 这种字符串压成人话（6h / 30m / 90s），给来源页直接显示。
func humanInterval(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	switch {
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		return d.String()
	}
}

func (m *sourceManager) set(st source.State) {
	m.mu.Lock()
	m.last[st.ID] = st
	m.mu.Unlock()
}

// load 读回上一次的状态，用于"失败时保留上次成功的结果"。
func (m *sourceManager) load(id string) (source.State, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.last[id]
	return st, ok
}

// ---- 周期拉取：订阅按各自的 interval 挂到统一调度器上 ----

// Attach 把"每个启用的来源一条周期任务"挂到调度队列，并把队列记下来：
// 以后 Web UI 里增删改订阅，写盘后调 resync 就能重新对齐，不用重启进程。
//
// 优先级取 sched.PrioritySource —— 订阅是节点池的输入，必须排在业务目标探测之前。
func (m *sourceManager) Attach(q *sched.Queue) {
	if q == nil {
		return
	}
	m.mu.Lock()
	m.q = q
	m.mu.Unlock()
	m.resync()
}

// resync 让调度器里的来源任务与 sources.yaml 对齐：新增的挂上、去掉的下掉。
// 已经挂着的任务用 Add 覆盖定义即可，Add 不会重置它的到期时间。
func (m *sourceManager) resync() { m.resyncAt(time.Now()) }

func (m *sourceManager) resyncAt(now time.Time) {
	m.mu.Lock()
	q := m.q
	m.mu.Unlock()
	if q == nil {
		return
	}
	f, err := source.Load(m.path)
	if err != nil {
		m.log.Error("读取来源配置失败，跳过周期任务对齐", "err", err)
		return
	}
	alive := map[string]bool{}
	for _, s := range f.Sources {
		name := "source:" + s.ID
		if !s.Enabled {
			q.Remove(name)
			m.mu.Lock()
			delete(m.mounted, name)
			m.mu.Unlock()
			continue
		}
		alive[name] = true
		id := s.ID
		every := s.Interval.Std()
		if every <= 0 {
			every = 30 * time.Minute
		}
		q.Add(sched.Job{
			Name:     name,
			Label:    "拉取来源 " + id,
			Priority: sched.PrioritySource,
			Interval: func() time.Duration { return every },
			Run: func(ctx context.Context) {
				if _, err := m.Refresh(ctx, id); err != nil {
					m.log.Warn("定时拉取来源失败", "source", id, "err", err)
				}
			},
			Detail: func() string {
				m.mu.Lock()
				defer m.mu.Unlock()
				if st, ok := m.last[id]; ok && st.LastRun != nil {
					return st.LastMsg
				}
				return ""
			},
		})
		m.mu.Lock()
		m.mounted[name] = true
		m.mu.Unlock()
	}
	// 配置里已经删掉的来源，把周期任务也撤掉，否则会一直对着一个不存在的 id 空跑。
	for _, name := range m.jobNames() {
		if !alive[name] {
			q.Remove(name)
			m.mu.Lock()
			delete(m.mounted, name)
			m.mu.Unlock()
		}
	}
}

// jobNames 是"当前挂在调度器上的来源任务名"。这里不查队列，直接按 last 与配置算不准，
// 所以单独记一份挂载快照。
func (m *sourceManager) jobNames() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.mounted))
	for name := range m.mounted {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// ---- 订阅与手动节点的增删改 ----

// SaveSource 新增或按 id 覆盖一条来源，写盘后重挂周期任务并立刻拉一次。
// 返回一句人话结果（拉了多少节点）。
func (m *sourceManager) SaveSource(ctx context.Context, s source.Source) (string, error) {
	f, err := m.loadOrInit()
	if err != nil {
		return "", err
	}
	if s.Type == "" {
		s.Type = "raw"
	}
	if s.OnMissing == "" {
		s.OnMissing = "keep"
	}
	replaced := false
	for i := range f.Sources {
		if f.Sources[i].ID == s.ID {
			// dialects 白名单在面板上没有入口，覆盖保存时沿用旧值：
			// 否则改一次拉取间隔就把白名单清空（接着 WalkDir 一个目录都不进，
			// 这条源从此"拉取成功但解析出 0 个节点"）。
			if len(s.Dialects) == 0 {
				s.Dialects = f.Sources[i].Dialects
			}
			f.Sources[i] = s
			replaced = true
			break
		}
	}
	if !replaced {
		f.Sources = append(f.Sources, s)
	}
	if err := source.Save(m.path, f); err != nil {
		return "", err
	}
	m.resync()
	msg := "已保存"
	if s.Enabled {
		if r, err := m.Refresh(ctx, s.ID); err == nil {
			msg = r
		} else {
			msg = "已保存，但首次拉取失败：" + err.Error()
		}
	}
	return msg, nil
}

// DeleteSource 删掉一条来源。节点本身留在池里（等 TTL 自然过期），
// 因为一次性导入的节点可能正被域名绑定用着，删订阅不该瞬断流量。
func (m *sourceManager) DeleteSource(id string) error {
	if id == manualID {
		return fmt.Errorf("手动节点不用删来源，清空内容即可")
	}
	f, err := m.loadOrInit()
	if err != nil {
		return err
	}
	out := f.Sources[:0]
	found := false
	for _, s := range f.Sources {
		if s.ID == id {
			found = true
			continue
		}
		out = append(out, s)
	}
	if !found {
		return fmt.Errorf("没有这个来源: %s", id)
	}
	f.Sources = out
	if err := source.Save(m.path, f); err != nil {
		return err
	}
	m.resync()
	return nil
}

// ManualText 返回手动节点文件的正文与解析出的节点数。
func (m *sourceManager) ManualText() (string, int) {
	raw, err := os.ReadFile(m.manualPath())
	if err != nil {
		return "", 0
	}
	text := string(raw)
	return text, len(collector.ParseRawText([]byte(text), manualID).Nodes)
}

// SaveManual 保存手动节点正文。写之前先解析一遍：一条都解析不出来就拒绝，
// 免得用户把一段乱七八糟的东西存进去、下次刷新把池里旧节点按 on_missing 清掉。
func (m *sourceManager) SaveManual(ctx context.Context, text string) (int, string, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var nodes int
	if strings.TrimSpace(text) != "" {
		nodes = len(collector.ParseRawText([]byte(text), manualID).Nodes)
		if nodes == 0 {
			return 0, "", fmt.Errorf("没解析出任何节点：每行一条 URI（ss:// vmess:// trojan:// vless:// hysteria2:// …）")
		}
	}
	p := m.manualPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return 0, "", err
	}
	old, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		return 0, "", err
	}
	_ = os.WriteFile(p+".bak", old, 0o644)
	// 手动节点对应的 local 来源要跟着存在，否则刷新这一步找不到它。
	if err := m.ensureManualSource(); err != nil {
		return 0, "", err
	}
	m.resync()
	msg, err := m.Refresh(ctx, manualID)
	if err != nil {
		return nodes, "", err
	}
	return nodes, msg, nil
}

// ensureManualSource 保证 sources.yaml 里有 manual 这条 local 来源。
// 用户从没手动加过节点时不写盘，免得平白多一条空来源。
func (m *sourceManager) ensureManualSource() error {
	f, err := m.loadOrInit()
	if err != nil {
		return err
	}
	for _, s := range f.Sources {
		if s.ID == manualID {
			return nil
		}
	}
	f.Sources = append(f.Sources, source.Source{
		ID: manualID, Type: "local", Path: "sources/manual.txt",
		Interval: config.Duration(0), Enabled: true, OnMissing: "keep",
	})
	return source.Save(m.path, f)
}

func (m *sourceManager) manualPath() string {
	return filepath.Join(m.root, "sources", "manual.txt")
}

func (m *sourceManager) loadOrInit() (*source.File, error) {
	f, err := source.Load(m.path)
	if err == nil {
		return f, nil
	}
	if !os.IsNotExist(err) {
		return nil, fmt.Errorf("读取来源配置失败: %w", err)
	}
	return &source.File{Version: 1}, nil
}

// resolveLocal 把 local 来源的相对 path 按配置根目录展开。
// 命令行 `seno collect` 的 cwd 不一定是配置根，所以这里必须显式拼。
func (m *sourceManager) resolveLocal(s source.Source) source.Source {
	if s.Type != "local" || s.Path == "" || filepath.IsAbs(s.Path) {
		return s
	}
	s.Path = filepath.Join(m.root, filepath.FromSlash(s.Path))
	return s
}

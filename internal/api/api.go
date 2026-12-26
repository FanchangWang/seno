package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/probe"
	"github.com/FanchangWang/seno/internal/rule"
	"github.com/FanchangWang/seno/internal/runtime"
	"github.com/FanchangWang/seno/internal/source"
	"github.com/FanchangWang/seno/internal/store"
	"github.com/FanchangWang/seno/internal/webui"
)

// Deps 是 API 依赖的运行时对象。后续阶段往这里加字段，不改构造签名。
type Deps struct {
	Store     *store.Store
	Token     string
	Version   string
	StartedAt time.Time
	Bypass    string
	Listen    string
	// APIListen 是面板自己的监听地址，用来告诉前端"面板是否只在本机可达"。
	APIListen string
	TUNOn     bool
	// Boot 返回进程启动进度；引导页换端口跳转后靠它显示"卡在哪一步"。
	Boot func() any

	Pool    *pool.Pool
	Prober  *probe.Scheduler
	Engine  *rule.Engine
	Warming func() bool

	// DNSListen 是 DNS 实际监听地址；DNSFakeIPs 返回映射表条数。
	DNSListen  string
	DNSFakeIPs func() int
	// TUNStats 返回 TUN 侧的 tcp/udp/dropped 计数；未启用 TUN 时为 nil。
	TUNStats func() (tcp, udp, dropped int64)
	// Routes 返回最近的真实连接选路记录（host 为空表示全部），用于排查
	// "某域名走了哪个节点"；未接运行时为 nil。
	Routes func(host string, limit int) []runtime.RouteHit

	// Connections / CloseConn / Traffic 供 Web UI 的连接与流量页使用。
	Connections func(limit int, includeClosed bool, host string) []runtime.ConnInfo
	CloseConn   func(id string) bool
	Traffic     func(window int) []runtime.TrafficPoint
	// Bindings / Unbind 供"域名 → 节点"绑定列表使用：看得见、能手动松手。
	Bindings func() []runtime.Binding
	Unbind   func(domain string) bool
	// DropNode 清理节点的域名绑定、缓存出站与熔断（停用/删除节点时调用）。
	DropNode func(id string) int

	// 以下字段供二期 Web UI 的读写页使用。
	ConfigPath   string
	Cfg          *config.Config
	RulesPath    string
	TargetsPath  string
	RuleSetsPath string
	LogFile      string
	// DataDir 是 geosite.dat / geoip.dat 所在目录，用于给 Web UI 列出分类清单。
	DataDir string
	// Restart 用同一份可执行文件重启进程；Windows 构建以外都是原地 exec。
	Restart func() error

	// ReloadRules 重新加载规则与目标并让探测跟着对账；保存后立即生效，不需要重启核心。
	ReloadRules func() error
	// Sources 返回"节点来源"页的数据（订阅源配置 + 上次刷新结果）。
	// RefreshSource 手动刷新一个来源，id 为空表示全部。
	Sources       func() []source.State
	RefreshSource func(ctx context.Context, id string) (string, error)
	// SaveSource 新增或按 id 覆盖一条来源（写 sources.yaml 后重挂周期任务并立即拉一次）。
	// DeleteSource 删一条来源；ManualNodes 读手动节点正文；SaveManual 保存手动节点。
	SaveSource   func(ctx context.Context, s source.Source) (string, error)
	DeleteSource func(id string) error
	ManualNodes  func() (string, int)
	SaveManual   func(ctx context.Context, text string) (int, string, error)
	// Alerts 返回页面顶部横幅要显示的告警（节点池空、目标全灭、来源拉取失败等）。
	// 只读内存状态，不做额外探测。
	Alerts func() []Alert
	// HotApply 把新配置里能就地生效的部分应用掉，返回"仍需重启才生效"的字段名。
	// 返回空切片表示这次修改已经完全生效。
	HotApply func(*config.Config) []string
	// RestartFields 是"改了必须重启核心"的设置字段清单（GET /api/settings 返回），
	// 前端用它给具体表单项打「需重启」标记。
	RestartFields []string
}

type Server struct {
	d Deps
	// token 用 atomic 存：改设置里的 api token 也要立即生效，不能等重启。
	token atomic.Value
	// apiListen 也走 atomic：面板换端口（只重启 Web UI 服务）后要立刻报出新地址。
	apiListen atomic.Value
}

func New(d Deps) *Server {
	s := &Server{d: d}
	s.token.Store(d.Token)
	s.apiListen.Store(d.APIListen)
	return s
}

// SetToken 热更新 API token（空字符串表示关闭鉴权）。
func (s *Server) SetToken(t string) { s.token.Store(t) }

// SetAPIListen 面板换端口后更新对外报告的监听地址。
func (s *Server) SetAPIListen(addr string) { s.apiListen.Store(addr) }

func (s *Server) currentAPIListen() string {
	v, _ := s.apiListen.Load().(string)
	return v
}

func (s *Server) currentToken() string {
	v, _ := s.token.Load().(string)
	return v
}

// Handler 返回带鉴权与路由的 http.Handler：/api/ 走鉴权后的接口层，
// 其余路径交给内嵌的 Web UI（单页应用）。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/status", s.handleStatus)
	// /api/sched 是调度队列的快照：正在跑什么、下一条什么时候、最近跑了哪些。
	// 概览页的"调度器"卡只渲染它，不在前端拼时间。
	mux.HandleFunc("GET /api/sched", s.handleSched)
	mux.HandleFunc("GET /api/nodes", s.handleNodes)
	mux.HandleFunc("PATCH /api/nodes/{id}", s.handlePatchNode)
	mux.HandleFunc("POST /api/nodes/batch", s.handleNodesBatch)
	mux.HandleFunc("GET /api/events", s.handleEvents)

	// 以下端点在第一期只占位，返回 501，避免客户端误以为功能已经可用。
	mux.HandleFunc("POST /api/probe", s.handleProbe)
	mux.HandleFunc("POST /api/nodes/probe", s.handleProbeNode)
	mux.HandleFunc("POST /api/core/restart", s.handleRestart)
	mux.HandleFunc("GET /api/routes/explain", s.handleExplain)
	mux.HandleFunc("GET /api/routes", s.handleRoutes)
	mux.HandleFunc("GET /api/connections", s.handleConnections)
	mux.HandleFunc("DELETE /api/connections/{id}", s.handleCloseConn)
	mux.HandleFunc("GET /api/bindings", s.handleBindings)
	mux.HandleFunc("DELETE /api/bindings/{domain}", s.handleUnbind)
	mux.HandleFunc("GET /api/traffic", s.handleTraffic)
	mux.HandleFunc("GET /api/probe/results", s.handleProbeResults)
	// /api/probes 按目标返回各自的通过节点：default 不通的路径换目标可能通，
	// 合并成一张表会让人误以为"这些节点都不可用"。
	mux.HandleFunc("GET /api/probes", s.handleProbeMap)
	mux.HandleFunc("GET /api/logs", s.handleLogs)
	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/settings", s.handlePutSettings)
	// 只在启动时自动跑一次的东西，也给页面留个手动入口：改完配置不用重启就能看结果。
	mux.HandleFunc("GET /api/config/check", s.handleConfigCheck)
	// 环境自检：配置对不对之外，还要看这台机器能不能跑（目录可写、盘与内存、
	// TUN 设备、端口）。服务在跑时端口必然被自己占着，所以这里跳过端口检查。
	mux.HandleFunc("GET /api/doctor", s.handleDoctor)
	// 配置导入导出：导出选文件选是否带 token，导入先拼完整配置体检再落盘。
	mux.HandleFunc("GET /api/config/export", s.handleConfigExport)
	mux.HandleFunc("POST /api/config/import", s.handleConfigImport)
	mux.HandleFunc("POST /api/config/import/preview", s.handleConfigImportPreview)
	mux.HandleFunc("GET /api/rules", s.handleGetRules)
	mux.HandleFunc("PUT /api/rules", s.handlePutRules)
	mux.HandleFunc("GET /api/targets", s.handleGetTargets)
	mux.HandleFunc("PUT /api/targets", s.handlePutTargets)
	mux.HandleFunc("GET /api/rulesets", s.handleGetRuleSets)
	mux.HandleFunc("PUT /api/rulesets", s.handlePutRuleSets)
	mux.HandleFunc("GET /api/catalog", s.handleCatalog)
	mux.HandleFunc("GET /api/net", s.handleNet)
	mux.HandleFunc("POST /api/import", s.handleImport)
	mux.HandleFunc("GET /api/sources", s.handleSources)
	mux.HandleFunc("POST /api/sources/refresh", s.handleSourceRefresh)
	mux.HandleFunc("POST /api/sources", s.handleSourceSave)
	mux.HandleFunc("DELETE /api/sources/{id}", s.handleSourceDelete)
	mux.HandleFunc("GET /api/sources/manual", s.handleManualGet)
	mux.HandleFunc("PUT /api/sources/manual", s.handleManualSave)
	mux.HandleFunc("GET /api/alerts", s.handleAlerts)
	mux.HandleFunc("GET /api/usage", s.handleUsage)

	root := http.NewServeMux()
	// 正常启动时 setup 端点只用于让前端确认"不需要初始化"，因此不鉴权。
	// 引导页写盘后可能换了端口，它带着新地址跨源来问启动进度，所以要放 CORS；
	// 这里只回"要不要初始化、启动到哪一步"，不含任何配置内容。
	root.HandleFunc("GET /api/setup/state", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		body := map[string]any{"needs_setup": false}
		if s.d.Boot != nil {
			body["boot"] = s.d.Boot()
		}
		writeJSON(w, http.StatusOK, body)
	})
	// 鉴权状态本身要能"没 token 也读得到"，否则前端永远不知道该不该弹输入框。
	root.HandleFunc("GET /api/auth", s.handleAuthState)
	root.Handle("/api/", s.withAuth(mux))
	root.Handle("/", webui.Handler())
	return root
}

// withAuth 在每个请求上校验 token。另外校验 Origin：本服务是"本机管理面板"，
// 浏览器里任何一个恶意页面都能对 127.0.0.1 发写请求，同源检查把这类跨站写挡在外面。
//
// token 只认请求头（Authorization / X-Api-Token），不接受 ?token=：查询串会进
// 访问日志、浏览器历史和 Referer，等于把凭据写在同一批地方。
func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
			writeErr(w, http.StatusForbidden, "跨站请求被拒绝")
			return
		}
		code, msg := s.checkToken(r)
		if code != 0 {
			writeErr(w, code, msg)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// reqSource 是请求的来路，决定 token 要查得多严。
type reqSource int

const (
	srcLocal reqSource = iota // 本机回环
	srcLAN                    // 私有网段、链路本地、CGNAT、IPv6 ULA
	srcWAN                    // 公网
)

func (s reqSource) String() string {
	switch s {
	case srcLocal:
		return "local"
	case srcLAN:
		return "lan"
	}
	return "wan"
}

// classify 只看 TCP 层来源地址，不看 X-Forwarded-For：后者客户端随手可伪造，
// 只有明确配置了"信任哪个反代"时才谈得上用它。
func classify(remote string) reqSource {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		// 解析不出来按最严处理：宁可多要一次 token，也不能把公网当本机放过。
		return srcWAN
	}
	a = a.Unmap()
	switch {
	case a.IsLoopback():
		return srcLocal
	case a.IsPrivate(), a.IsLinkLocalUnicast(), isULA(a):
		return srcLAN
	case a.Is4() && a.As4()[0] == 100 && a.As4()[1]&0xc0 == 64:
		// 100.64.0.0/10：运营商级 NAT，家里多一层 NAT 也会落到这里。
		return srcLAN
	}
	return srcWAN
}

func isULA(a netip.Addr) bool {
	if !a.Is6() {
		return false
	}
	b := a.As16()
	return b[0]&0xfe == 0xfc
}

// checkToken 按来源分级校验：本机免填；配了 token 则本机以外都要带；
// 没配 token 时局域网放行（页面会给风险提示），公网直接拒绝。
//
// 还有一道与来源无关的闸：Host 必须是 IP 或 localhost。理由见 hostIsIP。
func (s *Server) checkToken(r *http.Request) (code int, msg string) {
	src := classify(r.RemoteAddr)
	tk := s.currentToken()
	trusted := hostIsIP(r.Host)
	if tk != "" && tokenMatches(r, tk) {
		return 0, ""
	}
	if !trusted {
		return http.StatusForbidden, "请用 IP 地址（或 localhost）打开面板：用域名访问可能被 DNS 重绑定攻击利用"
	}
	if tk == "" {
		if src == srcWAN {
			return http.StatusForbidden, "没有配置 API Token，不允许从外网访问面板"
		}
		return 0, ""
	}
	if src == srcLocal {
		return 0, ""
	}
	return http.StatusUnauthorized, "需要 API Token"
}

// hostIsIP 判断请求的 Host 是不是 IP 字面量（含 [::1]）或 localhost。
//
// 为什么不是"能用就行"：浏览器里任何一个恶意页面都能对自己域名发请求，只要把域名
// 解析到 127.0.0.1，它连过来的来源就是本机、Origin 与 Host 也天然一致，同源检查
// 完全看不出来。这类 DNS 重绑定攻击唯一的破绽是 Host 是个域名，所以这里只认 IP。
// 自建反代用域名访问时仍可用，只是必须带 Token。
func hostIsIP(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	_, err := netip.ParseAddr(host)
	return err == nil
}

// tokenMatches 用定长比较：普通 != 会在第一个不同的字节就返回，逐字节泄露前缀。
func tokenMatches(r *http.Request, tk string) bool {
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if got == "" {
		got = r.Header.Get("X-Api-Token")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(tk)) == 1
}

// authState 是 /api/auth 的响应，前端拿它渲染侧栏那个 Token 状态。
// 这里只暴露"配没配 token、面板开在哪、你这条请求算哪种来路"，不回传 token 本身，
// 也不回传任何需要先鉴权才能知道的信息，所以这个端点不鉴权。
type authState struct {
	TokenSet   bool   `json:"token_set"`
	APIListen  string `json:"api_listen"`
	APILAN     bool   `json:"api_lan"`
	Source     string `json:"source"`
	Authorized bool   `json:"authorized"`
	NeedToken  bool   `json:"need_token"`
	Blocked    bool   `json:"blocked"`
	// Reason 说明"为什么被拒"：wan=公网来源没配 Token，host=用域名打开面板。
	// 两种情况要给用户完全不同的下一步，前端据此换文案。
	Reason string `json:"reason,omitempty"`
}

func (s *Server) handleAuthState(w http.ResponseWriter, r *http.Request) {
	src := classify(r.RemoteAddr)
	tk := s.currentToken()
	st := authState{
		TokenSet:  tk != "",
		APIListen: s.currentAPIListen(),
		APILAN:    !config.IsLoopbackListen(s.currentAPIListen()),
		Source:    src.String(),
	}
	// 与 checkToken 同一口径：这里说"已授权"，实际请求就必须真的放行。
	switch {
	case tk != "" && tokenMatches(r, tk):
		st.Authorized = true
	case !hostIsIP(r.Host):
		st.Blocked, st.Reason = true, "host"
	case src == srcWAN && tk == "":
		st.Blocked, st.Reason = true, "wan"
	case src == srcLocal || tk == "":
		st.Authorized = true
	}
	st.NeedToken = !st.Authorized && !st.Blocked && tk != ""
	writeJSON(w, http.StatusOK, st)
}

// sameOrigin 判断请求是否来自本面板自己。没有 Origin 头（curl、命令行工具）视为通过。
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	var total, enabled int
	if s.d.Pool != nil {
		for _, n := range s.d.Pool.List() {
			total++
			if n.Enabled == nil || *n.Enabled {
				enabled++
			}
		}
	} else {
		var err error
		total, enabled, err = s.d.Store.CountNodes(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	warming := false
	if s.d.Warming != nil {
		warming = s.d.Warming()
	}
	// passed 是"至少有一个目标通过的节点数"，与节点页的"通过 N"同一个口径；
	// 概览原来只给 enabled/total，看起来像全部可用，和节点页的 4 个对不上。
	// 只统计"此刻仍启用且在池里"的节点：探测结论会跨重启恢复，源删了节点、
	// 节点被停用或换了源之后，结论里仍留着旧 NodeID，直接数会让概览出现
	// "通过 7 / 总数 0"这种自相矛盾。
	passedNodes := 0
	if s.d.Prober != nil {
		var live map[string]struct{}
		if s.d.Pool != nil {
			live = make(map[string]struct{}, total)
			for _, n := range s.d.Pool.Active() {
				live[n.ID] = struct{}{}
			}
		}
		seen := make(map[string]struct{}, 64)
		for name := range s.d.Prober.Snapshot() {
			for _, res := range s.d.Prober.Ordered(name) {
				if live != nil {
					if _, ok := live[res.NodeID]; !ok {
						continue
					}
				}
				seen[res.NodeID] = struct{}{}
			}
		}
		passedNodes = len(seen)
	}
	body := map[string]any{
		"version":    s.d.Version,
		"uptime_sec": int(time.Since(s.d.StartedAt).Seconds()),
		"listen":     s.d.Listen,
		"bypass":     s.d.Bypass,
		"tun":        s.d.TUNOn,
		"warming":    warming,
		"nodes":      map[string]int{"total": total, "enabled": enabled, "passed": passedNodes},
	}
	if s.d.TUNStats != nil {
		tcp, udp, dropped := s.d.TUNStats()
		body["tun_stats"] = map[string]int64{"tcp_conns": tcp, "udp_packets": udp, "udp_dropped": dropped}
	}
	if s.d.DNSListen != "" {
		dns := map[string]any{"listen": s.d.DNSListen}
		if s.d.DNSFakeIPs != nil {
			dns["fake_ips"] = s.d.DNSFakeIPs()
		}
		body["dns"] = dns
	}
	if s.d.Prober != nil {
		body["targets"] = s.d.Prober.Snapshot()
		// 探测进度：running / 已完成 / 正在探测的路径，供节点页显示"探测中、等待探测"。
		body["probe"] = s.d.Prober.Progress()
	}
	writeJSON(w, http.StatusOK, body)
}

// handleSched 返回调度队列的快照：正在跑的、排在前面的、最近跑过的。
// 单队列串行是这套系统的核心约束，把它摆到概览上，用户才能判断
// "刚点的探测为什么还没开始跑"——它前面还压着一条两分钟的任务。
func (s *Server) handleSched(w http.ResponseWriter, r *http.Request) {
	if s.d.Prober == nil {
		writeErr(w, http.StatusNotImplemented, "探测器未初始化")
		return
	}
	writeJSON(w, http.StatusOK, s.d.Prober.Queue().Snapshot())
}

// handleProbe 触发一轮探测；不带 target 时触发全部目标（插队到队首执行）。
// force=1 先丢弃内存里的结论再重探，用来验证"现在到底哪些路径还能用"；
// 指定 target 时只影响该目标，方便逐个目标核对，不会把所有目标一起翻一遍。
func (s *Server) handleProbe(w http.ResponseWriter, r *http.Request) {
	if s.d.Prober == nil {
		writeErr(w, http.StatusNotImplemented, "探测器未初始化")
		return
	}
	var body struct {
		Target string `json:"target"`
		Force  bool   `json:"force"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&body)
	}
	target := strings.TrimSpace(body.Target)
	if target == "" {
		target = strings.TrimSpace(r.URL.Query().Get("target"))
	}
	force := body.Force || r.URL.Query().Get("force") == "1"
	if force {
		if target == "" {
			s.d.Prober.ForceRescan()
			writeJSON(w, http.StatusAccepted, map[string]any{"triggered": "all", "force": true})
			return
		}
		if !s.d.Prober.ForceRescanTarget(target) {
			writeErr(w, http.StatusNotFound, "目标不存在: "+target)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"triggered": target, "force": true})
		return
	}
	if target == "" {
		s.d.Prober.TriggerAll()
		writeJSON(w, http.StatusOK, map[string]any{"triggered": "all"})
		return
	}
	s.d.Prober.Trigger(target)
	writeJSON(w, http.StatusOK, map[string]any{"triggered": target})
}

// handleProbeNode 立即探测单个节点（默认 default 目标），同步返回结论。
//
// 与整轮探测不同，这条路径不受每目标预算限制、也不去抖：用户点"探测这一条"
// 就是想立刻知道这个节点通不通，等 2 秒去抖再等一轮队列没有意义。
func (s *Server) handleProbeNode(w http.ResponseWriter, r *http.Request) {
	if s.d.Prober == nil {
		writeErr(w, http.StatusNotImplemented, "探测器未初始化")
		return
	}
	var body struct {
		ID     string `json:"id"`
		Target string `json:"target"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体必须是 JSON")
		return
	}
	if strings.TrimSpace(body.ID) == "" {
		writeErr(w, http.StatusBadRequest, "缺少节点 id")
		return
	}
	if body.Target == "" {
		body.Target = rule.DefaultTarget
	}
	// 单条同步探测要覆盖"地区检查（最多 45s）+ 主请求"，给 90s。
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	res, err := s.d.Prober.ProbeNode(ctx, body.Target, body.ID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

// handleRestart 重启核心：用同一份可执行文件与参数重新拉起进程。
// 先返回 202 再重启，避免客户端把"连接被断开"当成失败。
func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if s.d.Restart == nil {
		writeErr(w, http.StatusNotImplemented, "当前构建不支持重启")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"restarting": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		if err := s.d.Restart(); err != nil {
			slog.Default().Error("重启核心失败", "err", err)
		}
	}()
}

// handleExplain 用与选路完全相同的规则引擎解释一个目标。
func (s *Server) handleExplain(w http.ResponseWriter, r *http.Request) {
	if s.d.Engine == nil {
		writeErr(w, http.StatusNotImplemented, "规则引擎未初始化")
		return
	}
	host := strings.TrimSpace(r.URL.Query().Get("host"))
	if host == "" {
		writeErr(w, http.StatusBadRequest, "缺少 host 参数")
		return
	}
	var ip netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		ip, host = a, ""
	}
	d, err := s.d.Engine.Decision(r.Context(), host, ip)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// handleRoutes 返回最近的真实连接选路记录（最新在前）。
// 查询参数：host 过滤域名，limit 限制条数（默认 20，上限 500）。
func (s *Server) handleRoutes(w http.ResponseWriter, r *http.Request) {
	if s.d.Routes == nil {
		writeErr(w, http.StatusNotImplemented, "运行时未提供选路记录")
		return
	}
	host := strings.TrimSpace(r.URL.Query().Get("host"))
	limit := 20
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeErr(w, http.StatusBadRequest, "limit 必须是正整数")
			return
		}
		limit = n
	}
	if limit > 500 {
		limit = 500
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"host":   host,
		"routes": s.d.Routes(host, limit),
	})
}

// probeTimes 汇总每个路径最近一次被探测的时间（跨全部目标取最新）。
func (s *Server) probeTimes() map[string]time.Time {
	out := map[string]time.Time{}
	if s.d.Prober == nil {
		return out
	}
	for name := range s.d.Prober.Snapshot() {
		for id, res := range s.d.Prober.Results(name) {
			if res == nil {
				continue
			}
			if res.At.After(out[id]) {
				out[id] = res.At
			}
		}
	}
	return out
}

// handleProbeMap 按目标返回各自的探测概况与通过节点列表。
//
// 关键点：不同目标的结论互不影响。default 上被墙卡住的路径，换一个目标可能就通，
// 所以这里必须是"每个目标一张表"，而不是把通过的路径合并去重。
func (s *Server) handleProbeMap(w http.ResponseWriter, r *http.Request) {
	if s.d.Prober == nil {
		writeErr(w, http.StatusNotImplemented, "探测器未初始化")
		return
	}
	snap := s.d.Prober.Snapshot()
	prog := map[string]probe.Progress{}
	for _, p := range s.d.Prober.Progress() {
		prog[p.Target] = p
	}
	names := make([]string, 0, len(snap))
	for name := range snap {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		st := snap[name]
		list := s.d.Prober.Ordered(name)
		nodes := make([]map[string]any, 0, len(list))
		for _, res := range list {
			item := map[string]any{
				"id": res.NodeID, "ttfb_ms": res.TTFB, "total_ms": res.Total,
				"at": res.At, "stale": res.Stale, "speed_bps": res.Speed,
			}
			if res.Region != "" {
				item["region"] = res.Region
			}
			if res.RegionName != "" {
				item["region_name"] = res.RegionName
			}
			item["label"] = res.NodeID
			if s.d.Pool != nil {
				if n, ok := s.d.Pool.Get(res.NodeID); ok {
					item["protocol"] = n.Protocol
					item["server"] = n.Server
					item["port"] = n.Port
					item["source"] = n.Source
					if len(n.Tags) > 0 {
						item["tags"] = n.Tags
					}
				}
			}
			nodes = append(nodes, item)
		}
		row := map[string]any{
			"target": name, "total": st.Total, "pass": st.Pass,
			"last_run": st.Last, "nodes": nodes,
		}
		if p, ok := prog[name]; ok {
			row["progress"] = p
		}
		out = append(out, row)
	}
	// 已配置但还没有任何结论的目标也要出现，否则页面上会"少一个目标"。
	if s.d.TargetsPath != "" {
		if tf, err := rule.LoadTargets(s.d.TargetsPath); err == nil {
			for i := range tf.Targets {
				name := tf.Targets[i].Name
				if _, ok := snap[name]; ok {
					continue
				}
				if !tf.Targets[i].IsEnabled() {
					continue
				}
				row := map[string]any{
					"target": name, "total": 0, "pass": 0, "nodes": []any{},
					"pending": true,
				}
				if p, ok := prog[name]; ok {
					row["progress"] = p
				}
				out = append(out, row)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": out})
}

// nodePath 是节点在某个目标上的通过结论（沿用 probe.Result 的字段名）。
type nodePath struct {
	Target string    `json:"target"`
	TTFB   int64     `json:"ttfb_ms"`
	Total  int64     `json:"total_ms"`
	Speed  float64   `json:"speed_bps,omitempty"`
	At     time.Time `json:"at"`
	Stale  bool      `json:"stale,omitempty"`
}

// nodeView 是节点页的一行：只带展示需要的信息，不泄露密码/UUID/私钥。
type nodeView struct {
	ID       string     `json:"id"`
	Name     string     `json:"name,omitempty"`
	Protocol string     `json:"protocol"`
	Server   string     `json:"server"`
	Port     int        `json:"port"`
	Source   string     `json:"source"`
	Enabled  bool       `json:"enabled"`
	Tags     []string   `json:"tags,omitempty"`
	Paths    []nodePath `json:"paths"`
	// Fail 是 default 目标上最近一次失败结论，供节点页说明"为什么没通过"。
	Fail *nodeFail `json:"fail,omitempty"`
	// LastProbeAt 是该路径最近一次被探测的时间（不论成败），节点页拿它显示"上次探测"。
	LastProbeAt time.Time `json:"last_probe_at,omitempty"`
}

// nodeFail 是失败结论的摘要：状态码 + 原因，时间戳用于判断是否过期。
type nodeFail struct {
	Status string    `json:"status"`
	Reason string    `json:"reason,omitempty"`
	Code   int       `json:"code,omitempty"`
	At     time.Time `json:"at"`
}

// handleNodes 默认只返回"存活层通过"的节点：204 探测通了才算活（阶段六口径）。
// ?all=1 返回全部（含尚未探测、已失败），供排查用。
//
// 口径改动的原因：以前"任何目标上有 PASS"就算通过，于是一批只在个别站点上偶然通的
// 节点会和真正常用的节点平起平坐。现在只有一个入口——204 存活层。
func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	showAll := r.URL.Query().Get("all") == "1"

	// alive 是存活层结论：default（204）通过的路径。nil 表示还没跑过首轮，
	// 这时不过滤，避免刚启动时节点页一片空白。
	var alive map[string]bool
	byNode := map[string][]nodePath{}
	fails := map[string]*probe.Result{}
	targets := 0
	if s.d.Prober != nil {
		for name := range s.d.Prober.Snapshot() {
			targets++
			for _, res := range s.d.Prober.Ordered(name) {
				byNode[res.NodeID] = append(byNode[res.NodeID], nodePath{
					Target: res.Target, TTFB: res.TTFB, Total: res.Total,
					Speed: res.Speed, At: res.At, Stale: res.Stale,
				})
			}
		}
		// 失败原因只看 default（基线目标）：它决定"这条路径到底活没活"，
		// 其他目标失败通常只是站点差异，写进节点页会误导。
		fails = s.d.Prober.Results(rule.DefaultTarget)
		alive = s.d.Prober.Alive()
	}
	isAlive := func(id string) bool { return alive == nil || alive[id] }

	// failOf 返回 default 目标上最近一次的失败结论（通过或还没测过时为 nil）。
	failOf := func(id string) *nodeFail {
		r := fails[id]
		if r == nil || r.Pass() {
			return nil
		}
		return &nodeFail{Status: r.Status, Reason: r.Err, Code: r.Code, At: r.At}
	}

	out := make([]nodeView, 0, 64)
	// pathsOf 取这条节点在各目标上的通过结论（没有就是空，节点页显示"未探测"）。
	pathsOf := func(id string) []nodePath { return byNode[id] }
	// lastAt 取"该节点所有通过结论里最新的时间"，没有通过结论时退回失败结论的时间。
	lastAt := func(id string, paths []nodePath) time.Time {
		var at time.Time
		for _, p := range paths {
			if p.At.After(at) {
				at = p.At
			}
		}
		if f := fails[id]; f != nil && f.At.After(at) {
			at = f.At
		}
		return at
	}
	// totalAll 是池内节点总数（含未通过的），与 status 的 nodes.total 同口径；
	// 节点页默认只列通过的，前端要拿它显示"通过 4 / 共 35"，否则容易读成"只有 4 个节点"。
	totalAll := 0
	if s.d.Pool != nil {
		for _, n := range s.d.Pool.List() {
			totalAll++
			paths := pathsOf(n.ID)
			if !showAll && !isAlive(n.ID) {
				continue
			}
			out = append(out, nodeView{
				ID: n.ID, Name: n.Name, Protocol: n.Protocol, Server: n.Server, Port: n.Port,
				Source: n.Source, Enabled: n.Enabled == nil || *n.Enabled, Tags: n.Tags,
				Paths: paths, Fail: failOf(n.ID), LastProbeAt: lastAt(n.ID, paths),
			})
		}
	} else {
		rows, err := s.d.Store.ListNodes(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		totalAll = len(rows)
		for _, n := range rows {
			paths := pathsOf(n.ID)
			if !showAll && !isAlive(n.ID) {
				continue
			}
			out = append(out, nodeView{
				ID: n.ID, Protocol: n.Protocol, Server: n.Server, Port: n.Port,
				Source: n.Source, Enabled: n.Enabled, Paths: paths, Fail: failOf(n.ID),
				LastProbeAt: lastAt(n.ID, paths),
			})
		}
	}

	// 通过的目标越多、延迟越低越靠前；同分按 ID 稳定排序。
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := bestTTFB(out[i].Paths), bestTTFB(out[j].Paths)
		if pi != pj {
			return pi < pj
		}
		return out[i].ID < out[j].ID
	})
	// passed 按"至少有一个目标通过"统计，与节点页显示的行数同一个口径。
	passedIDs := make(map[string]struct{}, len(byNode))
	if alive != nil {
		for id := range alive {
			passedIDs[id] = struct{}{}
		}
	} else {
		for id := range byNode {
			passedIDs[id] = struct{}{}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"nodes":   out,
		"targets": targets,
		"passed":  len(passedIDs),
		"total":   totalAll,
		"all":     showAll,
	})
}

// handleSources 返回节点来源列表（只读）：订阅源配置 + 上次拉取结果，
// 让人能看清"节点池里的节点是从哪儿来的"。
func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) {
	if s.d.Sources == nil {
		writeJSON(w, http.StatusOK, map[string]any{"sources": []source.State{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": s.d.Sources()})
}

// handleSourceRefresh 手动刷新一个来源（body 里的 id 为空表示全部）。
func (s *Server) handleSourceRefresh(w http.ResponseWriter, r *http.Request) {
	if s.d.RefreshSource == nil {
		writeErr(w, http.StatusNotImplemented, "当前构建不支持手动刷新来源")
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	// 允许空 body：= 刷新全部。
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 180*time.Second)
	defer cancel()
	msg, err := s.d.RefreshSource(ctx, body.ID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

func bestTTFB(paths []nodePath) int64 {
	best := int64(1 << 62)
	for _, p := range paths {
		// 0 表示这条结论没测延迟，不能当成最快排到最前。
		if p.TTFB <= 0 {
			continue
		}
		if p.TTFB < best {
			best = p.TTFB
		}
	}
	return best
}

// setNodeEnabled 切换节点启用状态并联动清理运行时状态：
// 停用立刻移除各目标的探测结论、域名绑定、缓存出站与熔断，否则目标页在整轮
// 重探前仍显示该节点、真实流量也可能继续打到缓存连接上；重新启用则安排一次
// 存活探测，不必等完整周期。
func (s *Server) setNodeEnabled(ctx context.Context, id string, on bool) error {
	if s.d.Pool != nil {
		if err := s.d.Pool.SetEnabled(ctx, id, on); err != nil {
			return err
		}
	} else if s.d.Store != nil {
		if err := s.d.Store.SetNodeEnabled(ctx, id, on); err != nil {
			return err
		}
	}
	if !on {
		if s.d.Prober != nil {
			s.d.Prober.RemoveNode(id)
		}
		if s.d.DropNode != nil {
			s.d.DropNode(id)
		}
	} else if s.d.Prober != nil {
		s.d.Prober.Nudge(rule.DefaultTarget)
	}
	return nil
}

func (s *Server) handlePatchNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if body.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "缺少 enabled 字段")
		return
	}
	if err := s.setNodeEnabled(r.Context(), id, *body.Enabled); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "enabled": *body.Enabled})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	evs, err := s.d.Store.RecentEvents(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if evs == nil {
		evs = []store.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// Serve 启动 API 服务，ctx 取消时优雅关闭。
func (s *Server) Serve(ctx context.Context, addr string) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		// 面板会被浏览器挂着一堆 keep-alive 连接：没有 IdleTimeout 时，
		// 关掉的标签页留下的空闲连接会一直占着 fd（设备上 LimitNOFILE 有限）。
		IdleTimeout: 60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	select {
	case err := <-errCh:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	}
}

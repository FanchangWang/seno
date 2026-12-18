package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/FanchangWang/seno/internal/assets"
	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/rule"
	"github.com/FanchangWang/seno/internal/source"
	senotun "github.com/FanchangWang/seno/internal/tun"
	"github.com/FanchangWang/seno/internal/webui"
)

// setupRequest 是引导页提交的字段子集，其余项沿用 config.Default()。
//
// 端口与"是否允许局域网访问"分开收：引导页和设置页用同一套控件，
// 不让用户在引导阶段手写 0.0.0.0:7890 这种地址。
type setupRequest struct {
	MixedPort    string   `json:"mixed_port"`
	MixedLAN     bool     `json:"mixed_lan"`
	APIPort      string   `json:"api_port"`
	APILAN       bool     `json:"api_lan"`
	Token        string   `json:"token"`
	DNSServers   []string `json:"dns_servers"`
	DNSPort      string   `json:"dns_port"`
	DNSLAN       bool     `json:"dns_lan"`
	TUN          bool     `json:"tun"`
	LogLevel     string   `json:"log_level"`
	LogAccess    bool     `json:"log_access"`
	LogConsole   bool     `json:"log_console"`
	GitHubMirror string   `json:"github_mirror"`

	// 节点来源：内置免费源是否启用、额外的订阅地址、手动贴的节点。
	BuiltinNodes bool     `json:"builtin_nodes"`
	SubURLs      []string `json:"sub_urls"`
	Manual       string   `json:"manual"`

	// 服务分流：勾选要预置的出厂服务目标（对应的分流规则会一起增删）。
	// 用指针区分"没传这个字段"（旧前端/脚本，保留全部出厂目标）与"传了空数组"（一个都不要）。
	Targets *[]string `json:"targets"`
}

// setupService 是引导页「服务分流」一步可勾选的一项：一个出厂 target 及配套规则。
type setupService struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Desc  string `json:"desc"`
	Rules string `json:"rules"`
}

// setupServices 列出出厂模板里除 default 以外的服务目标，按使用场景分组排列：
// AI 服务 → 开发工具 → 影音 → 社交与通讯，组内高频的在前。
// 名字必须与 templates/rules/targets.yaml 一致（有单测盯着，改模板时别漏）。
func setupServices() []setupService {
	return []setupService{
		// AI 服务
		{Name: "gemini", Label: "Gemini", Desc: "让 Gemini 自己回答出口地区，过滤不支持的地区", Rules: "Google Gemini 相关域名走它"},
		{Name: "chatgpt", Label: "ChatGPT", Desc: "按出口地区白名单过滤，减少风控页", Rules: "chatgpt.com、openai.com 等走它"},
		// 开发工具
		{Name: "github", Label: "GitHub", Desc: "检验页面可达，并下载 4 MiB 测试克隆与下载速度", Rules: "github.com、github-copilot 相关域名走它"},
		// 影音
		{Name: "youtube", Label: "YouTube", Desc: "校验页面可达，并下载 4 MiB 测速", Rules: "youtube 相关域名走它"},
		// 社交与通讯（X 主站与图片视频挨着，方便对照）
		{Name: "xage", Label: "X（主站）", Desc: "限定不会弹年龄墙的出口地区，附带页面校验", Rules: "x.com 走它"},
		{Name: "xvideo", Label: "X（图片与视频）", Desc: "校验图片与视频 CDN 可通，并测 2 MiB 吞吐", Rules: "twitter 相关域名走它"},
		{Name: "telegram", Label: "Telegram", Desc: "校验网页版可达与正文特征", Rules: "telegram 域名与客户端 IP 段走它"},
	}
}

// builtinSourceID 是出厂模板里那条内置免费节点源的 id，
// 引导页选择"不要内置节点"时按它剔除。改模板里的 id 记得同步这里。
const builtinSourceID = "ipupdate"

// joinHostPort 把"端口 + 是否允许局域网"拼回配置里的 host:port。
// 端口为空返回空串（调用方据此保留默认值或表示不监听）。
func joinHostPort(port string, lan bool) string {
	port = strings.TrimSpace(port)
	if port == "" {
		return ""
	}
	if lan {
		return "0.0.0.0:" + port
	}
	return "127.0.0.1:" + port
}

func validPort(s string) bool {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	return err == nil && n >= 1 && n <= 65535
}

// portUsable 试绑一下地址，返回给人看的错误（成功返回 nil）。
// 引导页自己正占着某个端口，用户填同一个端口不算冲突，所以要按端口号放过。
func portUsable(addr, selfAddr string) error {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s 格式不对", addr)
	}
	if sameAddrPort(addr, selfAddr) {
		return nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		host, _, _ := net.SplitHostPort(addr)
		if hint := freePortNear(host, port); hint != "" {
			return fmt.Errorf("%s 在本机用不了（可能被系统保留或被别的程序占用），可以换成 %s", addr, hint)
		}
		return fmt.Errorf("%s 在本机用不了（可能被系统保留或被别的程序占用），换一个试试", addr)
	}
	_ = ln.Close()
	return nil
}

// sameAddrPort 只比端口号：0.0.0.0:9090 与 127.0.0.1:9090 在本机是同一个端口。
func sameAddrPort(a, b string) bool {
	_, pa, errA := net.SplitHostPort(strings.TrimSpace(a))
	_, pb, errB := net.SplitHostPort(strings.TrimSpace(b))
	return errA == nil && errB == nil && pa == pb
}

// freePortNear 从给定端口往上找一个本机能绑的端口，用在错误提示和引导页预填上。
// Windows 上常见一整段端口被系统保留（比如 7845-7944），所以要多试几个。
func freePortNear(host, port string) string {
	base, err := strconv.Atoi(port)
	if err != nil {
		return ""
	}
	cands := make([]int, 0, 16)
	for i := 1; i <= 10; i++ {
		cands = append(cands, base+i)
	}
	cands = append(cands, 17890, 19090, 28080)
	for _, p := range cands {
		if p < 1 || p > 65535 {
			continue
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(p)))
		if err != nil {
			continue
		}
		_ = ln.Close()
		return strconv.Itoa(p)
	}
	return ""
}

// defaultPortHint 检查出厂默认的混合/面板端口，第一个绑不上的就给个替代值。
func defaultPortHint(selfAddr string) map[string]any {
	def := config.Default()
	for _, it := range []struct {
		field string
		label string
		addr  string
	}{
		{"mixed", "混合端口", def.Listen.Mixed},
		{"api", "面板端口", def.Listen.API},
	} {
		if it.addr == "" || portUsable(it.addr, selfAddr) == nil {
			continue
		}
		host, port, err := net.SplitHostPort(it.addr)
		if err != nil {
			continue
		}
		s := freePortNear(host, port)
		if s == "" {
			continue
		}
		return map[string]any{"field": it.field, "label": it.label, "bad": port, "suggest": s}
	}
	return nil
}

// setupAddr 决定引导页监听哪个地址。
//
// 规则跟正式启动一致，不做"悄悄往后挪一位"：
//   - `-api` 指定了就用它，占用了直接报错，让用户自己换；
//   - 没指定就用 127.0.0.1:9090，被占用同样报错。
//
// 以前这里会从 9090 顺着 9091…9094 试，用户指定 19190 也会被无视，
// 面板实际落在哪个端口全看运气。
func setupAddr(apiAddr string) (string, error) {
	addr := strings.TrimSpace(apiAddr)
	if addr == "" {
		addr = "127.0.0.1:9090"
	} else if !strings.Contains(addr, ":") {
		addr = "127.0.0.1:" + addr
	}
	if err := tryListen(addr); err != nil {
		return "", fmt.Errorf("Web UI 地址 %s 用不了（%v）；换一个端口重试，例如 -api 127.0.0.1:9091", addr, err)
	}
	return addr, nil
}

// RunSetup 在缺少配置文件时提供 Web 引导，写盘后返回，由调用方继续正常启动。
func RunSetup(ctx context.Context, cfgPath string, ws *webService, apiAddr string, extra func() map[string]any) error {
	addr, err := setupAddr(apiAddr)
	if err != nil {
		return err
	}

	done := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }
	if err := ws.start(addr, setupHandler(cfgPath, ws, finish, extra)); err != nil {
		return fmt.Errorf("初始化服务: %w", err)
	}

	fmt.Fprintf(os.Stderr, "\n  seno 未找到配置文件 %s，已进入初始化模式\n  请在浏览器打开 http://%s\n\n", cfgPath, ws.Addr())

	sig, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	canceled := false
	select {
	case <-sig.Done():
		fmt.Fprintln(os.Stderr, "  初始化已取消")
		canceled = true
	case <-done:
		fmt.Fprintln(os.Stderr, "  配置已写入，继续启动")
	}
	if canceled {
		// 上层据此直接退出，而不是继续走到"配置不存在"的错误。
		return ErrSetupCanceled
	}
	return nil
}

// ErrSetupCanceled 表示用户在引导过程中中断（Ctrl+C）。
var ErrSetupCanceled = errors.New("初始化已取消")

func setupHandler(cfgPath string, ws *webService, finish func(), extra func() map[string]any) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/setup/state", func(w http.ResponseWriter, r *http.Request) {
		wd, _ := os.Getwd()
		body := map[string]any{
			"needs_setup": true,
			"api":         ws.Addr(),
			"dir":         wd,
			"config_path": cfgPath,
		}
		// 引导期间 geo 正在后台预下载，进度一起给出去，用户填表时就知道省了多少时间。
		if extra != nil {
			if v := extra(); v != nil {
				body["geo_warm"] = v
			}
		}
		// 出厂默认端口在本机可能绑不上（Windows 上 7890 常落进系统保留段），
		// 提前算一个能用的端口给前端预填，省得用户到提交那一步才撞墙。
		if h := defaultPortHint(ws.Addr()); h != nil {
			body["port_hint"] = h
		}
		// 平台能力：当前平台能不能起 TUN。配置里照写开关，运行时做不到会降级并提示，
		// 以后某个平台支持了 TUN，这里跟着变就行。
		body["platform"] = map[string]any{
			"goos":       runtime.GOOS,
			"tun":        senotun.Supported(),
			"tun_reason": senotun.Reason(),
		}
		body["services"] = setupServices()
		writeSetupJSON(w, http.StatusOK, body)
	})

	// 端口预检：第 1 步点"下一步"就查，别等填完四页表单才说端口不能用。
	// 只做"现在能不能绑"的判断，不写盘、不占端口（试绑后立刻释放）。
	mux.HandleFunc("POST /api/setup/portcheck", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			MixedPort string `json:"mixed_port"`
			MixedLAN  bool   `json:"mixed_lan"`
			APIPort   string `json:"api_port"`
			APILAN    bool   `json:"api_lan"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&p); err != nil {
			writeSetupJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON: " + err.Error()})
			return
		}
		out := map[string]any{"ok": true}
		for _, it := range []struct {
			field string
			label string
			port  string
			lan   bool
		}{
			{"mixed", "混合端口", p.MixedPort, p.MixedLAN},
			{"api", "面板端口", p.APIPort, p.APILAN},
		} {
			port := strings.TrimSpace(it.port)
			if port == "" {
				out["ok"] = false
				out[it.field] = map[string]any{"ok": false, "error": it.label + "不能为空"}
				continue
			}
			if !validPort(port) {
				out["ok"] = false
				out[it.field] = map[string]any{"ok": false, "error": it.label + "必须是 1-65535 之间的数字"}
				continue
			}
			if err := portUsable(joinHostPort(port, it.lan), ws.Addr()); err != nil {
				out["ok"] = false
				out[it.field] = map[string]any{"ok": false, "error": err.Error()}
				continue
			}
			out[it.field] = map[string]any{"ok": true}
		}
		writeSetupJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("POST /api/setup", func(w http.ResponseWriter, r *http.Request) {
		var p setupRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		if err := dec.Decode(&p); err != nil {
			writeSetupJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON: " + err.Error()})
			return
		}
		cfg := config.Default()
		for _, pv := range []struct {
			name string
			v    string
		}{{"混合端口", p.MixedPort}, {"面板端口", p.APIPort}, {"DNS 端口", p.DNSPort}} {
			if strings.TrimSpace(pv.v) != "" && !validPort(pv.v) {
				writeSetupJSON(w, http.StatusBadRequest, map[string]string{"error": pv.name + "必须是 1-65535 之间的数字"})
				return
			}
		}
		if v := joinHostPort(p.MixedPort, p.MixedLAN); v != "" {
			cfg.Listen.Mixed = v
		}
		if v := joinHostPort(p.APIPort, p.APILAN); v != "" {
			cfg.Listen.API = v
		}
		cfg.Listen.APIToken = strings.TrimSpace(p.Token)
		var servers []string
		for _, s := range p.DNSServers {
			if s = strings.TrimSpace(s); s != "" {
				servers = append(servers, s)
			}
		}
		if len(servers) > 0 {
			cfg.DNS.Servers = servers
		}
		cfg.DNS.Listen = joinHostPort(p.DNSPort, p.DNSLAN)
		// TUN 开关照写进配置：当前平台做不到时由启动阶段降级（tun.Supported），
		// 不在这里替用户改配置，也不让配置因为这个起不来。
		cfg.TUN.Enabled = p.TUN
		if v := strings.TrimSpace(p.LogLevel); v != "" {
			cfg.Log.Level = v
		}
		cfg.Log.Access = p.LogAccess
		cfg.Log.Console = p.LogConsole
		cfg.Fetch.GitHubMirror = strings.TrimSpace(p.GitHubMirror)

		if err := cfg.Validate(); err != nil {
			writeSetupJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		// 端口先试着绑一下再写盘：不然配置写进去了、进程起来才报"端口用不了"，
		// 用户还得回来改一遍。Windows 上 7890 常被系统保留端口占用，最容易踩。
		if err := portUsable(cfg.Listen.Mixed, ws.Addr()); err != nil {
			writeSetupJSON(w, http.StatusBadRequest, map[string]string{"error": "混合端口 " + err.Error()})
			return
		}
		if err := portUsable(cfg.Listen.API, ws.Addr()); err != nil {
			writeSetupJSON(w, http.StatusBadRequest, map[string]string{"error": "面板端口 " + err.Error()})
			return
		}
		data, err := yaml.Marshal(cfg)
		if err != nil {
			writeSetupJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if err := writeSetupFile(cfgPath, data); err != nil {
			writeSetupJSON(w, http.StatusInternalServerError, map[string]string{"error": "写配置失败: " + err.Error()})
			return
		}
		// 模板释放到配置文件所在目录（config/）：rules/、sources/ 与运行期
		// data/、logs/、tmp/ 都在这一层，跟 seno 用哪个工作目录启动无关。
		root := filepath.Dir(cfgPath)
		wrote, err := assets.Install(root)
		if err != nil {
			writeSetupJSON(w, http.StatusInternalServerError, map[string]string{"error": "释放出厂模板失败: " + err.Error()})
			return
		}
		// 模板里带的是"内置订阅 + 一条示例订阅"，引导页的选择要覆盖它：
		// 不然用户明明取消了内置源，配置里还留着一条 enabled。
		if err := applySetupSources(root, p); err != nil {
			writeSetupJSON(w, http.StatusInternalServerError, map[string]string{"error": "写入节点来源失败: " + err.Error()})
			return
		}
		// 引导页没勾的服务目标要连目标和配套规则一起删，避免规则引用不存在的目标。
		if err := applySetupTargets(root, p); err != nil {
			writeSetupJSON(w, http.StatusInternalServerError, map[string]string{"error": "写入服务分流失败: " + err.Error()})
			return
		}
		// 面板端口：先把新监听准备好，响应发出去之后再切——在响应里把旧监听关掉
		// 会把这次提交掐断，浏览器那边就成了"提交失败"。端口号没变（只是从回环放到
		// 0.0.0.0）时不跳转，页面留在原地址，由启动进度页接着轮询。
		resp := map[string]any{"ok": true, "written": wrote}
		samePort := sameAddrPort(cfg.Listen.API, ws.Addr())
		commit, err := ws.prepare(cfg.Listen.API, bootStatusHandler())
		if err != nil {
			writeSetupJSON(w, http.StatusBadRequest, map[string]string{
				"error": "面板端口 " + cfg.Listen.API + " 起不来: " + err.Error()})
			return
		}
		if commit != nil && !samePort {
			resp["url"] = "http://" + probeAddr(cfg.Listen.API) + "/"
		}
		writeSetupJSON(w, http.StatusOK, resp)
		// 分块响应不 Flush 可能还压在缓冲区里，切监听前先确保字节已经发出去。
		_ = http.NewResponseController(w).Flush()
		if commit != nil {
			commit()
		}
		finish()
	})

	// 引导阶段同样由内嵌前端提供页面，只是接口换成 setup 的两个端点。
	mux.Handle("/", webui.Handler())

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
			http.Error(w, "初始化页面只允许本机访问", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// applySetupSources 按引导页的选择重写 sources/sources.yaml：
// 内置源可留可删、额外的订阅逐条加成 raw 来源、手动节点落到 manual.txt。
//
// 时序上必须在 assets.Install 之后：先让模板铺出带注释的出厂文件，
// 再读回来增删，这样结果仍是一次正常的 source.Save（校验 + .bak）。
func applySetupSources(root string, p setupRequest) error {
	dir := filepath.Join(root, "sources")
	path := filepath.Join(dir, "sources.yaml")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := source.Load(path)
	if err != nil {
		f = &source.File{Version: 1}
	}

	out := make([]source.Source, 0, len(f.Sources)+len(p.SubURLs)+1)
	seen := map[string]bool{}
	for _, s := range f.Sources {
		switch s.ID {
		case builtinSourceID:
			// 出厂内置的免费节点源：勾了就留，不勾就删。
			if p.BuiltinNodes {
				out = append(out, s)
				seen[s.ID] = true
			}
			continue
		case "my-subscription":
			// 模板里的示例订阅地址是假的，引导阶段不需要它。
			continue
		case manualID:
			// 手动节点按这次填的内容重建。
			continue
		}
		out = append(out, s)
		seen[s.ID] = true
	}

	idx := 0
	for _, u := range p.SubURLs {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		for {
			idx++
			id := fmt.Sprintf("sub%d", idx)
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, source.Source{
				ID: id, Type: "raw", URL: u, Enabled: true,
				Interval: config.Duration(6 * time.Hour), OnMissing: "keep",
			})
			break
		}
	}

	if text := strings.TrimSpace(p.Manual); text != "" {
		if err := os.WriteFile(filepath.Join(dir, "manual.txt"), []byte(text+"\n"), 0o600); err != nil {
			return err
		}
		out = append(out, source.Source{
			ID: manualID, Type: "local", Path: "sources/manual.txt", Enabled: true,
			Interval: config.Duration(0), OnMissing: "keep",
		})
	}

	return source.Save(path, &source.File{Version: 1, Sources: out})
}

// applySetupTargets 按引导页「服务分流」的勾选裁剪出厂模板：
// 没勾的 target 删掉，同时删掉 action 指向它的规则（x 规则引用 xage、
// telegram-site/ip 引用 telegram 这类名字不一致的情况靠 action 匹配兜住）。
// default 与 private/final、国内基线规则永远保留。
//
// 全选时不写任何文件：保留出厂模板里的注释，也让默认路径跟以前完全一致。
func applySetupTargets(root string, p setupRequest) error {
	if p.Targets == nil {
		return nil
	}
	keep := map[string]bool{rule.DefaultTarget: true}
	for _, n := range *p.Targets {
		if n = strings.TrimSpace(n); n != "" {
			keep[n] = true
		}
	}
	dir := filepath.Join(root, "rules")
	tpath := filepath.Join(dir, "targets.yaml")
	rpath := filepath.Join(dir, "rules.yaml")

	tf, err := rule.LoadTargets(tpath)
	if err != nil {
		return err
	}
	keptTargets := make([]rule.Target, 0, len(tf.Targets))
	removed := map[string]bool{}
	for _, t := range tf.Targets {
		if t.Name == rule.DefaultTarget || keep[t.Name] {
			keptTargets = append(keptTargets, t)
			continue
		}
		removed[t.Name] = true
	}
	if len(removed) == 0 {
		return nil
	}
	tf.Targets = keptTargets
	if err := rule.ValidateTargetsFile(tf); err != nil {
		return err
	}

	rf, err := rule.LoadRules(rpath)
	if err != nil {
		return err
	}
	keptRules := make([]rule.Rule, 0, len(rf.Rules))
	for _, r := range rf.Rules {
		// ReservedAction 是 direct / proxy 这类保留动作，不是目标名。
		if !rule.ReservedAction(r.Action) && removed[r.Action] {
			continue
		}
		keptRules = append(keptRules, r)
	}
	rf.Rules = keptRules
	// 两份都改完再校验：规则里不能再有任何指向已删目标的 action。
	if err := rule.ValidateRulesFile(rf, tf); err != nil {
		return err
	}

	// 先写规则再写目标：万一中间失败，规则里不再引用已删目标，旧目标文件仍然合法，
	// 不会留下"规则引用了不存在的目标"这种启动即报错的半截配置。
	if err := rule.SaveRules(rpath, rf); err != nil {
		return err
	}
	raw, err := yaml.Marshal(tf)
	if err != nil {
		return err
	}
	return writeSetupFileMode(tpath, raw, 0o644)
}

func writeSetupFile(path string, data []byte) error {
	// 配置文件里有 API Token，只给属主读写。
	return writeSetupFileMode(path, data, 0o600)
}

func writeSetupFileMode(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writeSetupJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

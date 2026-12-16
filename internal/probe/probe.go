// Package probe 负责对探测目标做一轮检测，形成"可用路径集合"。
//
// 阶段三只实现最小闭环：状态/内容判定、TTFB、PASS/FAIL 结论。
// 调度、排序权重、熔断与持久化在阶段四。
package probe

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	"github.com/FanchangWang/seno/internal/outbound"
	"github.com/FanchangWang/seno/internal/rule"
	"github.com/FanchangWang/seno/internal/version"
)

// 结论码。
const (
	Pass              = "PASS"
	StatusMismatch    = "STATUS_MISMATCH"
	ContentBlocked    = "CONTENT_BLOCKED"
	ContentTooShort   = "CONTENT_TOO_SHORT"
	RegionBlocked     = "REGION_BLOCKED"
	Timeout           = "TIMEOUT"
	ConnError         = "CONN_ERROR"
	NoProbeData       = "NO_PROBE_DATA"
	NoCandidate       = "NO_CANDIDATE"
	maxBodyBytes      = 2 << 20
	maxRedirectsCount = 3
	// defaultRegionCheck 是取"这条路径出口在哪个国家"的轻量端点：
	// 只有几百字节纯文本，比抓一个 800KB 的落地页再找文案可靠得多。
	defaultRegionCheck = "https://www.cloudflare.com/cdn-cgi/trace"
	// regionCheckGemini 是 region_check 的特殊值：不问任何第三方 IP 库，
	// 直接问 Gemini 自己"你把我当成哪个地区"，返回它前端 K4WWud 的原话。
	regionCheckGemini = "gemini"
	browserUA         = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	// regionExtraBudget 是给地区检查额外留的时间：查 Gemini 要看它自己的首页与 RPC。
	regionExtraBudget = 45 * time.Second
	// regionTimeout 是地区检查自身的上限，超过就判 CONN_ERROR，避免拖垮整轮。
	regionTimeout = 45 * time.Second
	// downloadTimeout 是单向吞吐测速的上限。慢节点拉 1MiB 也要给它跑完的时间，
	// 但它不能拖住整轮：45s 已经远大于 1MiB 在 50KB/s 下所需的时间。
	downloadTimeout = 45 * time.Second
)

// Result 是一条路径在一个目标上的探测结论。
type Result struct {
	Target string  `json:"target"`
	NodeID string  `json:"node_id"`
	Status string  `json:"status"`
	Code   int     `json:"code,omitempty"`
	TTFB   int64   `json:"ttfb_ms"`
	Total  int64   `json:"total_ms"`
	Bytes  int64   `json:"bytes,omitempty"`
	Speed  float64 `json:"speed_bps,omitempty"`
	Stale  bool    `json:"stale,omitempty"`
	// Region 是这条路径的出口国家（ISO 两位码），由 region_check 端点得出。
	Region string `json:"region,omitempty"`
	// RegionName 是判定方的原话（Gemini 会返回 "Hong Kong" 这种写法），
	// 用于在界面上直接显示"Gemini 认为你在哪"。
	RegionName string    `json:"region_name,omitempty"`
	At         time.Time `json:"at"`
	Err        string    `json:"err,omitempty"`
}

// Pass 表示该路径可用。
func (r *Result) Pass() bool { return r != nil && r.Status == Pass }

// Runner 对单条路径执行一次探测。
//
// 它刻意不保存结论：结论表只在 Scheduler 里有一份（results/order），
// 每个目标一轮跑完由 storeBatch 整体替换。以前 Runner 自己也存一份，
// 两份表各自过期，读取的人还得猜该信哪一份。
type Runner struct {
	dial *netx.Dialer
	log  *slog.Logger
	// maxBytes / timeout 来自设置页（probe.max_bytes / probe.timeout），
	// 目标自己没配时用它们兜底。热更新只改这两个值，不动任何结论。
	maxBytes int64
	timeout  time.Duration

	// mu 只保护上面两个数字（SetLimits 会并发改写）。
	mu sync.RWMutex
}

// NewRunner 构造探测器。maxBytes 是下载测速上限（<=0 时用 5 MiB），
// timeout 是单条路径的默认超时（<=0 时用 10 秒）。
func NewRunner(dial *netx.Dialer, log *slog.Logger, maxBytes int64, timeout time.Duration) *Runner {
	if log == nil {
		log = slog.Default()
	}
	if maxBytes <= 0 {
		maxBytes = 5 << 20
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Runner{dial: dial, log: log, maxBytes: maxBytes, timeout: timeout}
}

// SetLimits 热更新测速上限与默认超时。
//
// 只改两个数字，不重建 Runner：重建会把内存里的探测结论一起丢掉，
// 用户改一下"测速下载上限"就得等一整轮重新探测。
func (r *Runner) SetLimits(maxBytes int64, timeout time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if maxBytes > 0 {
		r.maxBytes = maxBytes
	}
	if timeout > 0 {
		r.timeout = timeout
	}
}

// limits 取当前的上限与默认超时（热更新安全）。
func (r *Runner) limits() (int64, time.Duration) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.maxBytes, r.timeout
}

// Probe 单条路径探测一次。任何错误都收敛成结论码，不返回 error。
//
// 判定顺序：地区 → 端点（主 + fallback）→ 状态 → 正文。
// 端点之间是"任一通过即通过"，存活目标靠它实现主端点与备用端点互补。
func (r *Runner) Probe(ctx context.Context, t *rule.Target, n *model.Node) *Result {
	// 目标自己没写 timeout 时用设置页的"单条超时"。
	_, defTimeout := r.limits()
	timeout := t.Timeout.Std()
	if timeout <= 0 {
		timeout = defTimeout
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	budget := timeout
	if hasRegionCheck(t) {
		budget += regionExtraBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	start := time.Now()
	res := &Result{Target: t.Name, NodeID: n.ID, At: time.Now()}
	defer func() {
		r.log.Debug("路径探测结论", "target", res.Target, "node", res.NodeID,
			"status", res.Status, "code", res.Code, "ttfb", res.TTFB, "total", res.Total, "err", res.Err)
	}()
	o, err := outbound.Build(n, r.dial, r.log)
	if err != nil {
		res.Status, res.Err = ConnError, err.Error()
		return res
	}
	// 探测是一次性连接：必须关掉，否则每轮每个节点都会留下一个 QUIC/WS 客户端
	// （hysteria2 每连接约 512KB 收发缓冲 + goroutine），几轮就能把 1GB 的机器撑到 OOM。
	defer o.Close()
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return o.DialContext(ctx, "tcp", addr)
		},
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: timeout,
		DisableKeepAlives:   true,
		ForceAttemptHTTP2:   false,
	}
	defer tr.CloseIdleConnections()

	// 地区与端点无关，先查一次；不在白名单直接判失败，省掉正文下载。
	if rc, ok := regionCheckOf(t); ok {
		rctx, rcancel := context.WithTimeout(ctx, regionTimeout)
		loc, rname, rerr := exitRegion(rctx, tr, regionSourceURL(rc.Source), regionTimeout)
		rcancel()
		res.Region, res.RegionName = loc, rname
		if rerr != nil {
			res.Status, res.Err = ConnError, "region: "+rerr.Error()
			res.Total = time.Since(start).Milliseconds()
			return res
		}
		if !regionAllowed(rc.Allow, loc) {
			res.Status = RegionBlocked
			who := loc
			if rname != "" && rname != loc {
				who = rname + "（" + loc + "）"
			}
			res.Err = fmt.Sprintf("出口 %s 不在允许地区（允许 %s）", who, strings.Join(rc.Allow, "/"))
			res.Total = time.Since(start).Milliseconds()
			return res
		}
	}

	eps := t.Endpoints()
	if len(eps) == 0 {
		res.Status, res.Err = ConnError, "目标没有配置 url"
		return res
	}
	var last *Result
	for _, ep := range eps {
		one := probeOne(ctx, tr, t, ep, timeout)
		one.Target, one.NodeID = t.Name, n.ID
		one.Region, one.RegionName = res.Region, res.RegionName
		one.Total = time.Since(start).Milliseconds()
		if one.Pass() {
			return one
		}
		last = one
	}
	if last == nil {
		res.Status, res.Err = ConnError, "所有端点都不可用"
		return res
	}
	return last
}

// probeOne 用一个端点判定一次：状态码 + 正文特征。
func probeOne(ctx context.Context, tr *http.Transport, t *rule.Target, ep string, timeout time.Duration) *Result {
	res := &Result{Target: t.Name, At: time.Now()}
	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !t.FollowsRedirect() || len(via) >= maxRedirectsCount {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep, nil)
	if err != nil {
		res.Status, res.Err = ConnError, err.Error()
		return res
	}
	req.Header.Set("User-Agent", version.ProbeUA())
	req.Header.Set("Accept", "*/*")
	// 固定界面语言，正文判定（如 Gemini 的地区提示）才不会随出口 IP 的语言漂移。
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	applyTargetHeaders(req, t)

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		res.Status = ConnError
		if errors.Is(err, context.DeadlineExceeded) {
			res.Status = Timeout
		}
		res.Err = err.Error()
		res.Total = time.Since(start).Milliseconds()
		return res
	}
	defer resp.Body.Close()
	res.Code = resp.StatusCode
	res.TTFB = time.Since(start).Milliseconds()

	bodies := bodyChecks(t)
	expect := expectOf(t)
	if len(bodies) == 0 {
		res.Total = time.Since(start).Milliseconds()
		if matchStatus(expect, resp.StatusCode) {
			res.Status = Pass
		} else {
			res.Status = StatusMismatch
			res.Err = fmt.Sprintf("状态 %d 不符合 %s", resp.StatusCode, expect.String())
		}
		return res
	}

	// 有正文判定时必须把内容读回来：状态码相同、内容完全不同（白屏、地区落地页、
	// 登录墙）是这类站点的常态，只看状态码等于没判。
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	res.Total = time.Since(start).Milliseconds()
	if err != nil {
		res.Status, res.Err = ContentTooShort, err.Error()
		return res
	}
	res.Bytes = int64(len(body))
	text := string(body)
	if !matchStatus(expect, resp.StatusCode) {
		res.Status = StatusMismatch
		res.Err = fmt.Sprintf("状态 %d 不符合 %s", resp.StatusCode, expect.String())
		return res
	}
	for _, c := range bodies {
		hit := strings.Contains(text, c.Value)
		if c.Not && hit {
			res.Status = ContentBlocked
			res.Err = labelOf(c, "命中 "+truncate(c.Value, 40))
			return res
		}
		if !c.Not && !hit {
			res.Status = ContentBlocked
			res.Err = labelOf(c, "缺少 "+truncate(c.Value, 40))
			return res
		}
	}
	res.Status = Pass
	return res
}

// expectOf 取状态码期望：checks 里显式的 status 优先，否则用顶层 expect_status。
func expectOf(t *rule.Target) rule.StatusSpec {
	for _, c := range t.Checks {
		if c.Type == rule.CheckStatus {
			if s, err := rule.ParseStatus(c.Value); err == nil {
				return s
			}
		}
	}
	return t.ExpectStatus
}

// bodyChecks 返回正文判定项（按声明顺序）。
func bodyChecks(t *rule.Target) []rule.Check {
	out := make([]rule.Check, 0, len(t.Checks))
	for _, c := range t.Checks {
		if c.Type == rule.CheckBody {
			out = append(out, c)
		}
	}
	return out
}

// regionCheckOf 返回地区判定项。
func regionCheckOf(t *rule.Target) (rule.Check, bool) {
	for _, c := range t.Checks {
		if c.Type == rule.CheckRegion {
			return c, true
		}
	}
	return rule.Check{}, false
}

func hasRegionCheck(t *rule.Target) bool {
	_, ok := regionCheckOf(t)
	return ok
}

// regionSourceURL 把来源名翻译成实际端点。
func regionSourceURL(source string) string {
	switch source {
	case rule.RegionSourceGemini:
		return regionCheckGemini
	default:
		return defaultRegionCheck
	}
}

// labelOf 优先用配置里的自定义文案。
func labelOf(c rule.Check, def string) string {
	if strings.TrimSpace(c.Label) != "" {
		return c.Label
	}
	return def
}

// applyTargetHeaders 给探测请求加上目标配置的请求头。
//
// 值支持 `@file:/path`，让 cookie 之类的东西留在单独文件里，不写进 YAML。
// 阶段六去掉了"看到 age_check: x 就自动补 bearer/csrf"的魔法：那属于站点知识，
// 现在归配置（需要的话把几个头直接写进 headers 里），代码只负责照发。
func applyTargetHeaders(req *http.Request, t *rule.Target) {
	for k, v := range t.Headers {
		if p, ok := strings.CutPrefix(v, "@file:"); ok {
			b, err := os.ReadFile(strings.TrimSpace(p))
			if err != nil {
				continue
			}
			v = strings.TrimSpace(string(b))
		}
		if v == "" {
			continue
		}
		req.Header.Set(k, v)
	}
}

// exitRegion 用给定 transport（即"这条路径"）请求 region_check 端点，
// 解析 loc=XX 得到出口国家。端点默认是 Cloudflare 的 trace 服务，
// 响应只有几百字节，代价比抓一个完整落地页低两个数量级。
func exitRegion(ctx context.Context, tr *http.Transport, url string, timeout time.Duration) (code, name string, err error) {
	if url == regionCheckGemini {
		name, err = geminiRegion(ctx, tr, timeout)
		if err != nil {
			return "", "", err
		}
		return geminiNameToCode(name), name, nil
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, url, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", version.ProbeUA())
	client := &http.Client{Transport: tr, Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if err != nil {
		return "", "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "loc="); ok {
			loc := strings.ToUpper(strings.TrimSpace(v))
			return loc, loc, nil
		}
	}
	return "", "", fmt.Errorf("%s 的响应里没有 loc=", url)
}

// geminiRegion 直接问 Gemini："这条出口你算哪个地区"。
//
// Gemini 前端首屏会调 batchexecute 的 K4WWud，响应里第一个数组元素就是
// 它按出口 IP 给出的地区名，例如 ["Hong Kong","SWML_DESCRIPTION_FROM_YOUR_INTERNET_ADDRESS",...]。
// 未登录也能调，不需要 at token，只要先从首页 HTML 里取到 f.sid 与 bl。
// 这样判定方就是 Gemini 自己，不受任何第三方 IP 库口径影响。
func geminiRegion(ctx context.Context, tr *http.Transport, timeout time.Duration) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := &http.Client{Transport: tr, Timeout: timeout}

	req, err := http.NewRequestWithContext(cctx, http.MethodGet, "https://gemini.google.com/app?hl=en", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	html, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gemini /app 返回 %d", resp.StatusCode)
	}
	sid := firstGroup(reFdrFJe, html, 1)
	bl := firstGroup(reCfb2h, html, 1)
	if sid == "" || bl == "" {
		return "", fmt.Errorf("gemini 首页缺少 f.sid/bl")
	}

	api := fmt.Sprintf("https://gemini.google.com/_/BardChatUi/data/batchexecute?rpcids=K4WWud&source-path=%%2Fapp&bl=%s&f.sid=%s&hl=en&rt=c",
		url.QueryEscape(bl), url.QueryEscape(sid))
	form := "f.req=" + url.QueryEscape(`[[["K4WWud","[[1],[\"en\"]]",null,"generic"]]]`)
	breq, err := http.NewRequestWithContext(cctx, http.MethodPost, api, strings.NewReader(form))
	if err != nil {
		return "", err
	}
	breq.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	breq.Header.Set("User-Agent", browserUA)
	breq.Header.Set("Accept-Language", "en-US,en;q=0.9")
	br, err := client.Do(breq)
	if err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(br.Body, 64<<10))
	br.Body.Close()
	if err != nil {
		return "", err
	}
	if m := reGeminiLoc.FindSubmatch(raw); m != nil {
		return string(m[1]), nil
	}
	// Gemini 直接拒绝时不会有地区串，把响应载荷带回去便于排错。
	s := string(raw)
	if i := strings.Index(s, `"K4WWud","`); i >= 0 {
		s = s[i+len(`"K4WWud","`):]
	}
	return "", fmt.Errorf("gemini K4WWud 无地区字段（%d 字节）：%s", len(raw), oneLine(s, 300))
}

// oneLine 把多行响应压成一行并截断，方便放进探测结论里展示。
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " ")), " ")
	if len(s) > n {
		s = s[:n]
	}
	return s
}

var (
	reFdrFJe = regexp.MustCompile(`"FdrFJe":\s*"?([-0-9]+)`)
	reCfb2h  = regexp.MustCompile(`"cfb2h":\s*"([^"]+)"`)
	// Gemini 把地区写成 "Shiraz, Fars Province, Iran" 这种城市级描述，
	// 载荷在响应里是转义过的一层字符串（[[\"Shiraz, ...\",\"SWML_...）。
	reGeminiLoc = regexp.MustCompile(`\\"([^"\\]{2,80})\\",\\"SWML_`)
)

// geminiNameToCode 把 Gemini 返回的地区名转成 ISO 两位码。
// Gemini 给的是 "Shiraz, Fars Province, Iran" 这种城市级描述，
// 所以先整体匹配，再取最后一个逗号后面的国家级片段，都不中则原样返回。
func geminiNameToCode(name string) string {
	norm := func(s string) string { return strings.ToUpper(strings.Join(strings.Fields(s), " ")) }
	if v, ok := geminiRegionCodes[norm(name)]; ok {
		return v
	}
	if parts := strings.Split(name, ","); len(parts) > 1 {
		if v, ok := geminiRegionCodes[norm(parts[len(parts)-1])]; ok {
			return v
		}
	}
	return norm(name)
}

var geminiRegionCodes = map[string]string{
	"HONG KONG": "HK", "TAIWAN": "TW", "JAPAN": "JP", "SOUTH KOREA": "KR", "KOREA": "KR",
	"SINGAPORE": "SG", "INDIA": "IN", "INDONESIA": "ID", "MALAYSIA": "MY", "PHILIPPINES": "PH",
	"THAILAND": "TH", "VIETNAM": "VN", "AUSTRALIA": "AU", "NEW ZEALAND": "NZ",
	"UNITED STATES": "US", "CANADA": "CA", "MEXICO": "MX", "BRAZIL": "BR", "ARGENTINA": "AR",
	"CHILE": "CL", "COLOMBIA": "CO", "PERU": "PE",
	"UNITED KINGDOM": "GB", "IRELAND": "IE", "FRANCE": "FR", "GERMANY": "DE", "ITALY": "IT",
	"SPAIN": "ES", "PORTUGAL": "PT", "NETHERLANDS": "NL", "BELGIUM": "BE", "SWITZERLAND": "CH",
	"AUSTRIA": "AT", "SWEDEN": "SE", "NORWAY": "NO", "DENMARK": "DK", "FINLAND": "FI",
	"POLAND": "PL", "CZECHIA": "CZ", "CZECH REPUBLIC": "CZ", "SLOVAKIA": "SK", "HUNGARY": "HU",
	"ROMANIA": "RO", "BULGARIA": "BG", "GREECE": "GR", "UKRAINE": "UA", "TURKEY": "TR",
	"TÜRKIYE": "TR", "ISRAEL": "IL", "SAUDI ARABIA": "SA", "UNITED ARAB EMIRATES": "AE",
	"EGYPT": "EG", "SOUTH AFRICA": "ZA", "NIGERIA": "NG", "KENYA": "KE",
	"CHINA": "CN", "RUSSIA": "RU", "IRAN": "IR", "CUBA": "CU", "SYRIA": "SY", "BELARUS": "BY",
	"USA": "US", "UK": "GB", "UAE": "AE", "UNITED STATES OF AMERICA": "US", "VIET NAM": "VN",
	"IRAN, ISLAMIC REPUBLIC OF": "IR", "KOREA, REPUBLIC OF": "KR", "TAIWAN, PROVINCE OF CHINA": "TW",
	"HONG KONG SAR": "HK", "MACAU": "MO", "MACAO": "MO", "THE NETHERLANDS": "NL",
	"CZECH REP.": "CZ", "GREAT BRITAIN": "GB",
}

// firstGroup 返回正则第 idx 个捕获组，未匹配返回空串。
func firstGroup(re *regexp.Regexp, b []byte, idx int) string {
	m := re.FindSubmatch(b)
	if len(m) <= idx {
		return ""
	}
	return string(m[idx])
}

// regionAllowed 判断出口国家是否在允许列表里（大小写不敏感）。
func regionAllowed(allow []string, loc string) bool {
	loc = strings.ToUpper(strings.TrimSpace(loc))
	for _, a := range allow {
		if strings.ToUpper(strings.TrimSpace(a)) == loc {
			return true
		}
	}
	return false
}

// Download 对一条通过的路径做一次吞吐测速。
//
// 由调度侧串行调用：并发下载会互相抢带宽，测出来的速度全是假的。
// 新建一条连接（而不是复用探测时的连接），避免把首包耗时算进吞吐。
func (r *Runner) Download(ctx context.Context, t *rule.Target, n *model.Node) (int64, float64, error) {
	if t.DownloadURL == "" {
		return 0, 0, nil
	}
	o, err := outbound.Build(n, r.dial, r.log)
	if err != nil {
		return 0, 0, err
	}
	defer o.Close()
	maxBytes, _ := r.limits()
	return measureDownload(ctx, o, t, maxBytes, r.log)
}

// measureDownload 完整拉取 download_url（流式读入并丢弃），得到实际字节数与速度。
// 上限取目标的 download_bytes，没配则用全局 max_bytes；失败只影响速度数据，
// 不改变 PASS 结论（"能打开但没测出速度"仍然要留在节点列表里）。
func measureDownload(ctx context.Context, o outbound.Outbound, t *rule.Target, maxBytes int64, log *slog.Logger) (int64, float64, error) {
	limit := t.DownloadBytes.Int64()
	if limit <= 0 {
		limit = maxBytes
	}
	dctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return o.DialContext(ctx, "tcp", addr)
		},
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: downloadTimeout}
	req, err := http.NewRequestWithContext(dctx, http.MethodGet, t.DownloadURL, nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("User-Agent", version.ProbeUA())
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()

	// 计时从"首字节之后"开始，前 warmBytes 不计。
	//
	// 之前从发请求开始计时，于是 1 MiB 的样本会被 1.5 s 的 TTFB 稀释：
	// 同一节点 5 MiB 样本算出 1.9 MB/s，换成 1 MiB 就只剩 400 KB/s，
	// 面板上看着像"网络突然变慢"，其实是量尺变短了。
	const warmBytes = 32 << 10
	buf := make([]byte, 32<<10)
	var total, timed int64
	var t0 time.Time
	for total < limit {
		want := int64(len(buf))
		if rest := limit - total; rest < want {
			want = rest
		}
		m, rerr := resp.Body.Read(buf[:want])
		if m > 0 {
			total += int64(m)
			if t0.IsZero() {
				if total >= warmBytes {
					t0 = time.Now()
				}
			} else {
				timed += int64(m)
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			log.Debug("下载测速中断", "target", t.Name, "bytes", total, "err", rerr)
			break
		}
	}
	if t0.IsZero() || timed <= 0 {
		// 样本比 warmBytes 还小（例如 204 或很小的文件），速度无从计算。
		return total, 0, nil
	}
	elapsed := time.Since(t0)
	if elapsed <= 0 {
		return total, 0, nil
	}
	return total, float64(timed) / elapsed.Seconds(), nil
}

func matchStatus(spec rule.StatusSpec, code int) bool {
	if spec.Any2xx {
		if code >= 200 && code < 300 {
			return true
		}
	}
	for _, c := range spec.Codes {
		if c == code {
			return true
		}
	}
	// 未配置 expect_status 时默认 2xx。
	if !spec.Any2xx && len(spec.Codes) == 0 {
		return code >= 200 && code < 300
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

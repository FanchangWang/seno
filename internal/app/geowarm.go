package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FanchangWang/seno/internal/fetchx"
	"github.com/FanchangWang/seno/internal/rule"
	"github.com/FanchangWang/seno/internal/version"
)

// geoWarm 是"服务刚起来、用户还在引导页填表"这段时间的 geo 预下载任务。
// 目的是把那几分钟从引导页之后挪到引导页之前——用户填表的功夫文件就到位了。
type geoWarm struct {
	done chan struct{}
	// cancel 让"引导提交之后还想继续跑"的预下载能被叫停：它在测速十几个加速源，
	// 一旦配置写盘、进入正式启动，就该按用户填的加速前缀自己下，不再等它慢慢挑。
	cancel context.CancelFunc

	// dataDir 是 geo 文件落地目录，snapshot 要拿它算"已下多少字节"。
	dataDir string

	startedAt time.Time

	mu  sync.Mutex
	res rule.WarmResult
	err error
}

// label 返回实际选中的加速源（"直连" 或前缀）。
func (w *geoWarm) label() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.res.Label == "" {
		return "未知来源"
	}
	return w.res.Label
}

func (w *geoWarm) errText() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err.Error()
	}
	if w.res.Err != nil {
		return w.res.Err.Error()
	}
	return "未知原因"
}

// startGeoWarm 只在"配置还没写"时启动：那是首次启动，用户必然要在引导页停留，
// 而且此时还没有用户自己的加速前缀可用。已有配置的启动不走这里，
// 免得内置源顶掉用户设置。
func startGeoWarm(ctx context.Context, cfgPath string) *geoWarm {
	if _, err := os.Stat(cfgPath); err == nil {
		return nil
	}
	root := filepath.Dir(cfgPath)
	dataDir := filepath.Join(root, "data")
	if len(rule.MissingGeoData(dataDir)) == 0 {
		return nil
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	wctx, cancel := context.WithCancel(ctx)
	w := &geoWarm{done: make(chan struct{}), cancel: cancel, dataDir: dataDir, startedAt: time.Now()}
	go func() {
		defer close(w.done)
		// rulesets.yaml 通常还没释放（引导页写完才有），读不到就用出厂地址。
		rs, err := rule.LoadRuleSets(filepath.Join(root, "rules", "rulesets.yaml"))
		if err != nil {
			rs = nil
		}
		// 一轮测速 + 下载失败不代表"这次没戏"：加速源抽风是常态（实测四个源同时
		// "5 秒没响应"，几分钟后同样的源又能下）。所以只要用户还在引导页、文件还没齐，
		// 就隔一会儿再来一轮，而不是失败一次就把后台任务结束掉——那等于把下载全推给提交之后。
		for {
			res := rule.WarmGeo(wctx, dataDir, rs, log)
			w.mu.Lock()
			w.res, w.err = res, res.Err
			w.mu.Unlock()
			if len(rule.MissingGeoData(dataDir)) == 0 {
				return
			}
			if wctx.Err() != nil {
				return
			}
			log.Info("预下载这一轮没成功，稍后重试", "err", res.Err)
			select {
			case <-wctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
		}
	}()
	return w
}

// snapshot 供引导页轮询：正在下 / 下好了 / 失败，以及选了哪个源。
func (w *geoWarm) snapshot() map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	done := false
	select {
	case <-w.done:
		done = true
	default:
	}
	out := map[string]any{
		"done":   done,
		"mirror": w.res.Label,
		"files":  w.res.Files,
		"probes": w.res.Probes,
		// 已落地字节：引导页靠它证明"现在就在下"，不然只有一句"测速中"，
		// 用户会以为要等提交表单后才开始下（其实是并行在跑）。
		"bytes": geoSize(w.dataDir),
	}
	if w.err != nil {
		out["err"] = w.err.Error()
	} else if w.res.Err != nil {
		out["err"] = w.res.Err.Error()
	}
	if !w.startedAt.IsZero() {
		out["elapsed_ms"] = time.Since(w.startedAt).Milliseconds()
	}
	return out
}

// ensureGeo 保证 geo 数据落地，返回启动进度里那一行的状态与说明。
//
// 这里"等到底"，不做"下 20 秒没完就扔后台"：
//   - geo 是规则的依赖，半成品状态下启动，用户会看到"规则莫名其妙不匹配"；
//   - 后台下完还得重启进程才生效，等于让用户为同一件事启动两次。
//
// 所以要么下完（绿），要么明确失败（黄，写清哪一步出错、引用 geo 的规则暂时不匹配）。
// 期间每秒把已落地字节写进进度行，长时间下载也看得见在动。硬上限 5 分钟。
func ensureGeo(ctx context.Context, dataDir, ruleSetsPath, rulesPath string, warm *geoWarm, logger *slog.Logger, report func(state, detail string)) (string, string) {
	if len(rule.MissingGeoData(dataDir)) == 0 {
		// 数据本来就在：结论是"有数据"，该给绿点。skip 是"这次不用做"，
		// 用在一条写着"已就绪"的行上会让人以为它没成。
		if note := geoCodeGap(rulesPath, dataDir); note != "" {
			return "warn", "已就绪 · " + note
		}
		return "ok", "已就绪"
	}
	const (
		// 总上限：geosite 约 2.4MB + geoip 精简包约 290KB，慢源也就一两分钟。
		// 留 4 分钟是给加速源抽风的余量，不是给正常下载的。
		geoLimit = 4 * time.Minute
		// 卡住判据：握手成功却一个字节不涨，才换源。有字节在涨就一直等。
		geoStall = 30 * time.Second
	)
	prog := newGeoProgress(dataDir, report)
	defer prog.Stop()

	if warm != nil {
		report("run", "启动期预下载（内置加速源测速中）")
		// 只给它 12 秒：这一步是"引导页填表时顺手下的"，用户提交后就不该再陪它
		// 一个个测加速源。超了就叫停，按配置里的加速前缀直接下（结果一样，路径更短）。
		select {
		case <-warm.done:
			if len(rule.MissingGeoData(dataDir)) == 0 {
				return "ok", "内置加速源下载完成 · " + warm.label()
			}
			logger.Warn("启动期预下载没成功，改用配置的加速前缀重下", "err", warm.errText())
		case <-time.After(12 * time.Second):
			logger.Info("启动期预下载还在测速，按配置的加速前缀直接下载")
			warm.cancel()
			select {
			case <-warm.done:
			case <-time.After(3 * time.Second):
			}
		case <-ctx.Done():
			return "skip", "启动被中断"
		}
	}
	missing := rule.MissingGeoData(dataDir)
	if len(missing) == 0 {
		return "ok", "已就绪"
	}
	rs, err := rule.LoadRuleSets(ruleSetsPath)
	if err != nil {
		logger.Warn("读取 rulesets.yaml 失败，跳过 geo 下载", "err", err)
		return "warn", "分类清单读不了，无法下载 geo"
	}
	logger.Info("geo 数据缺失，开始下载", "files", strings.Join(missing, ","))

	// 按候选加速源依次试，每个源最多 geoPerMirror；全部失败才算这一步失败。
	// 换源要改全局默认前缀：DownloadGeoData 内部用 fetchx.Rewrite 改写 URL。
	orig := fetchx.Prefix()
	defer fetchx.SetDefault(orig)

	limitCtx, cancelAll := context.WithTimeout(ctx, geoLimit)
	defer cancelAll()

	var lastErr error
	var lastLabel string
	cands := geoMirrors(orig)
	for i, m := range cands {
		if len(rule.MissingGeoData(dataDir)) == 0 {
			break
		}
		fetchx.SetDefault(m)
		label := rule.MirrorLabel(m)
		prog.SetLabel(label)
		prog.SetTotal(geoTotal(limitCtx, rs))
		lastLabel = label
		report("run", fmt.Sprintf("%s · 下载 %s（源 %d/%d）", label, strings.Join(rule.MissingGeoData(dataDir), "、"), i+1, len(cands)))

		mctx, mcancel := context.WithCancel(limitCtx)
		stalled := watchStall(mctx, mcancel, dataDir, geoStall)
		_, derr := rule.DownloadGeoData(mctx, dataDir, rs, false, logger)
		stall := stalled()
		mcancel()
		if derr == nil && len(rule.MissingGeoData(dataDir)) == 0 {
			fetchx.SetDefault(m)
			detail := "已下载 " + humanMB(geoSize(dataDir)) + " · " + label
			if note := geoCodeGap(rulesPath, dataDir); note != "" {
				return "warn", detail + " · " + note
			}
			return "ok", detail
		}
		switch {
		case stall:
			lastErr = fmt.Errorf("%s 卡住不动（%d 秒没涨），换源", label, int(geoStall.Seconds()))
			logger.Warn("geo 源卡住不动，换下一个", "mirror", label)
		case derr != nil:
			lastErr = derr
			logger.Warn("geo 没从这个源下下来，换下一个", "mirror", label, "err", shortErr(derr))
		default:
			lastErr = fmt.Errorf("%s 没下完", label)
		}
	}
	if len(rule.MissingGeoData(dataDir)) == 0 {
		detail := "已下载 " + humanMB(geoSize(dataDir))
		if note := geoCodeGap(rulesPath, dataDir); note != "" {
			return "warn", detail + " · " + note
		}
		return "ok", detail
	}
	// 失败也把前缀留在用户配置的那个上，别让后续请求被最后的试探源改写。
	fetchx.SetDefault(orig)
	msg := "换够源也没下下来"
	if lastErr != nil {
		msg = "下载失败：" + shortErr(lastErr)
	}
	logger.Warn("geo 数据下载失败，引用它的规则将不匹配", "last", lastLabel)
	return "warn", msg + "（引用 geo 的规则暂时不匹配）"
}

// geoCodeGap 检查"规则里用到的 geoip 分类，数据里到底有没有"。
//
// 默认取的是只含 cn / private 的精简包：规则里如果有人写了 jp、us，
// 引擎只会安静地不命中，看着像规则失效。所以在启动这一行直接点出来。
func geoCodeGap(rulesPath, dataDir string) string {
	if strings.TrimSpace(rulesPath) == "" {
		return ""
	}
	rf, err := rule.LoadRules(rulesPath)
	if err != nil || rf == nil || len(rf.Rules) == 0 {
		return ""
	}
	need := map[string]bool{}
	for _, r := range rf.Rules {
		if r.Match == nil || r.Match.Type != "geoip" {
			continue
		}
		for _, v := range r.Match.Value {
			need[strings.ToLower(strings.TrimSpace(v))] = true
		}
	}
	if len(need) == 0 {
		return ""
	}
	codes, err := rule.ListGeoIPCodes(filepath.Join(dataDir, rule.GeoFileIP))
	if err != nil || len(codes) == 0 {
		return ""
	}
	have := map[string]bool{}
	for _, c := range codes {
		have[strings.ToLower(c)] = true
	}
	var missing []string
	for k := range need {
		if !have[k] {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	sort.Strings(missing)
	return "geoip 数据里没有 " + strings.Join(missing, "、") + "（引用它的规则不会命中）"
}

// geoMirrors 给出尝试顺序：用户配置的在前，然后是内置的几个，最后直连。
func geoMirrors(configured string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	if configured != "" {
		add(configured)
	}
	for _, m := range rule.PrewarmMirrors {
		add(m)
	}
	return out
}

// geoSize 返回两个 geo 文件在磁盘上的合计大小（含下载中的 .tmp）。
//
// 必须算 .tmp：downloader 是先写 <name>.<pid>.tmp 再 rename，只看最终文件名的话
// 整个下载过程都会显示"0 MB"，看着像卡死。
func geoSize(dataDir string) int64 {
	ents, err := os.ReadDir(dataDir)
	if err != nil {
		return 0
	}
	var size int64
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "geoip.dat") && !strings.HasPrefix(name, "geosite.dat") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			size += fi.Size()
		}
	}
	return size
}

// shortErr 把底层错误压成一行：启动页那一列放不下整段 dial tcp 细节。
func shortErr(err error) string {
	s := strings.TrimSpace(err.Error())
	if i := strings.IndexByte(s, '\n'); i > 0 {
		s = s[:i]
	}
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}

// geoProgress 每秒把"已下 / 总量 · 速度 · 还需多久"写进进度行。
//
// 只报一个不动的数字（"下载中 2.3 MB"）跟卡死没区别：慢源上几十秒才涨一点，
// 用户看不出是在走还是断了。所以给速度与剩余时间，速度掉到 0 也一眼能看见。
type geoProgress struct {
	dataDir string
	report  func(state, detail string)
	label   atomic.Value
	total   atomic.Int64
	stop    chan struct{}
	once    sync.Once
}

func newGeoProgress(dataDir string, report func(state, detail string)) *geoProgress {
	p := &geoProgress{dataDir: dataDir, report: report, stop: make(chan struct{})}
	p.label.Store("")
	go p.loop()
	return p
}

func (p *geoProgress) SetLabel(s string) { p.label.Store(s) }
func (p *geoProgress) SetTotal(n int64)  { p.total.Store(n) }

func (p *geoProgress) Stop() {
	p.once.Do(func() { close(p.stop) })
}

func (p *geoProgress) loop() {
	start := time.Now()
	sizes := make([]int64, 0, 6)
	sizes = append(sizes, geoSize(p.dataDir))
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			size := geoSize(p.dataDir)
			sizes = append(sizes, size)
			if len(sizes) > 6 {
				sizes = sizes[1:]
			}
			// 5 秒滑动平均：两个文件是并发下的，单看一秒会因为"一个下完了、另一个还在握手"
			// 掉到 0，看着像卡住。
			var kbps float64
			if span := float64(len(sizes) - 1); span > 0 {
				kbps = float64(sizes[len(sizes)-1]-sizes[0]) / 1024 / span
			}

			src, _ := p.label.Load().(string)
			var b strings.Builder
			if src != "" {
				b.WriteString(src)
				b.WriteString(" ")
			}
			b.WriteString(humanMB(size))
			if total := p.total.Load(); total > size {
				b.WriteString(" / " + humanMB(total))
			}
			b.WriteString(fmt.Sprintf(" · %s/s", humanKB(kbps)))
			if total := p.total.Load(); total > size && kbps > 4 {
				left := time.Duration(float64(total-size)/1024/kbps) * time.Second
				b.WriteString(" · 还需 " + humanLeft(left))
			}
			b.WriteString(fmt.Sprintf(" · 已用 %ds", int(time.Since(start).Seconds())))
			p.report("run", b.String())
		}
	}
}

// geoTotal 问一下两个文件各多大，用来算"还需多久"。拿不到就返回 0（只报已下与速度）。
func geoTotal(ctx context.Context, rs *rule.RuleSets) int64 {
	if rs == nil {
		return 0
	}
	var total int64
	for _, raw := range []string{rs.GeositeURL, rs.GeoIPURL} {
		u := fetchx.Rewrite(raw)
		if u == "" {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		req, err := http.NewRequestWithContext(cctx, http.MethodHead, u, nil)
		if err == nil {
			req.Header.Set("User-Agent", version.UA())
			if resp, herr := http.DefaultClient.Do(req); herr == nil {
				if resp.Body != nil {
					resp.Body.Close()
				}
				if resp.ContentLength > 0 {
					total += resp.ContentLength
				}
			}
		}
		cancel()
	}
	return total
}

// watchStall 盯"字节数还涨不涨"：连续 d 没涨就取消这次尝试，返回是否因卡住被取消。
func watchStall(ctx context.Context, cancel context.CancelFunc, dataDir string, d time.Duration) func() bool {
	var stalled atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		last, lastAt := geoSize(dataDir), time.Now()
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				if size := geoSize(dataDir); size != last {
					last, lastAt = size, now
					continue
				}
				// 握手之后要等首包，给 d 的宽限；之后连续 d 不涨才算卡住。
				if now.Sub(lastAt) >= d {
					stalled.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	return func() bool {
		<-done
		return stalled.Load()
	}
}

func humanKB(kbps float64) string {
	if kbps < 1 {
		return "0 KB"
	}
	if kbps >= 1024 {
		return fmt.Sprintf("%.1f MB", kbps/1024)
	}
	return fmt.Sprintf("%.0f KB", kbps)
}

func humanLeft(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	return fmt.Sprintf("%d 分 %d 秒", int(d.Minutes()), int(d.Seconds())%60)
}

func humanMB(n int64) string {
	if n <= 0 {
		return "0 MB"
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}

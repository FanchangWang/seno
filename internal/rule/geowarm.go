package rule

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/fetchx"
	"github.com/FanchangWang/seno/internal/version"
)

// 出厂下载地址。rulesets.yaml 由引导页写完才释放，而 geo 预热要赶在引导页
// 之前就开始，所以这里必须自带一份默认地址，不能依赖配置文件存在。
const (
	DefaultGeositeURL = "https://github.com/v2fly/domain-list-community/releases/latest/download/dlc.dat"
	DefaultGeoIPURL   = "https://github.com/Loyalsoldier/geoip/releases/latest/download/geoip-only-cn-private.dat"
)

// PrewarmMirrors 是只在"第一次启动、还没写过任何配置"时使用的内置加速源。
// 空串代表直连——海外机器往往直连最快，所以它也参加测速。
// 预热结束（无论成败）就再也不用这些前缀；之后一律走用户配置的
// fetch.github_mirror，用户改前缀不会被这里的名单覆盖。
var PrewarmMirrors = []string{
	"",
	"https://gh-proxy.org",
	"https://ghproxy.net",
}

// probeBudget / probeBytes 决定测速精度：读前 256KB，单源最多 5 秒。
// 只测一小段而不是整个文件——16MB 的 geoip 逐个下完再比，热身就失去意义了。
// 5 秒也是"全部源都不通"时的上限：用户不该在引导页干等太久才知道加速源没用。
const (
	probeBudget = 5 * time.Second
	probeBytes  = 256 << 10
	probeFloor  = 32 << 10 // 少于这个数说明连接很差，按失败处理
)

// SourceProbe 是一个加速源的测速结果。
type SourceProbe struct {
	Prefix string `json:"prefix"`
	Label  string `json:"label"`
	URL    string `json:"url"`
	Bytes  int64  `json:"bytes"`
	MS     int64  `json:"ms"`
	KBps   int64  `json:"kbps"`
	Err    string `json:"err,omitempty"`
}

// WarmResult 是预下载的结论，供启动进度与诊断页展示。
type WarmResult struct {
	Prefix string        `json:"prefix"`
	Label  string        `json:"label"`
	Files  []string      `json:"files"`
	Probes []SourceProbe `json:"probes,omitempty"`
	Err    error         `json:"-"`
}

// MirrorLabel 把前缀转成人看的名字。
func MirrorLabel(prefix string) string {
	if strings.TrimSpace(prefix) == "" {
		return "直连"
	}
	return prefix
}

// WarmGeo 在引导页之前就把 geo 数据下好：先对所有内置加速源测速，
// 再从最快的开始逐个尝试，任一个能把缺失文件下完就收工。
// rs 可为 nil（此时用出厂地址）；返回的 Err 只在"全部源都失败"时非空，
// 调用方通常记日志后继续启动。
func WarmGeo(ctx context.Context, dataDir string, rs *RuleSets, log *slog.Logger) WarmResult {
	var res WarmResult
	if log == nil {
		log = slog.Default()
	}
	missing := MissingGeoData(dataDir)
	if len(missing) == 0 {
		return res
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		res.Err = err
		return res
	}
	raw := geoDownloadURL(GeoFileIP, rs)

	log.Info("预下载 geo 数据：先测速内置加速源", "files", strings.Join(missing, ","), "sources", len(usableMirrors(raw)))
	probes := probeSources(ctx, raw, usableMirrors(raw), probeBudget)
	res.Probes = probes
	for _, p := range probes {
		if p.Err != "" {
			log.Warn("加速源不可用", "mirror", p.Label, "err", p.Err)
			continue
		}
		log.Info("加速源测速", "mirror", p.Label, "kbps", p.KBps, "ms", p.MS)
	}

	want := make(map[string]bool, len(missing))
	for _, n := range missing {
		want[n] = true
	}
	changed := false // 一次尝试之后缺失文件是否变了（可能被别的进程补齐）

	var lastErr error
	for _, p := range probes {
		if p.Err != "" {
			continue
		}
		if changed {
			missing = MissingGeoData(dataDir)
			if len(missing) == 0 {
				break
			}
			want = make(map[string]bool, len(missing))
			for _, n := range missing {
				want[n] = true
			}
			changed = false
		}
		m := fetchx.New(p.Prefix)
		var (
			mu    sync.Mutex
			wg    sync.WaitGroup
			wrote []string
			errs  []string
		)
		for _, f := range geoFiles {
			if !want[f.name] {
				continue
			}
			url := m.Rewrite(geoDownloadURL(f.name, rs))
			if url == "" {
				continue
			}
			wg.Add(1)
			go func(name, url string) {
				defer wg.Done()
				dctx, cancel := context.WithTimeout(ctx, downloadBudget(p.KBps))
				defer cancel()
				log.Info("下载 geo 数据", "file", name, "mirror", p.Label, "url", url)
				n, err := downloadFile(dctx, url, filepath.Join(dataDir, name))
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					log.Warn("geo 数据下载失败", "file", name, "mirror", p.Label, "err", err)
					errs = append(errs, name+": "+shortErr(err))
					return
				}
				log.Info("geo 数据已就绪", "file", name, "mirror", p.Label, "bytes", n)
				wrote = append(wrote, name)
			}(f.name, url)
		}
		wg.Wait()
		changed = true
		if len(errs) == 0 {
			res.Prefix, res.Label = p.Prefix, p.Label
			res.Files = wrote
			return res
		}
		lastErr = fmt.Errorf("%s: %s", p.Label, strings.Join(errs, "；"))
	}
	if len(MissingGeoData(dataDir)) == 0 {
		res.Files = missing
		return res
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("内置加速源全部不可用")
	}
	res.Err = lastErr
	return res
}

// geoDownloadURL 优先用 rulesets.yaml 的地址，缺省用出厂地址。
func geoDownloadURL(name string, rs *RuleSets) string {
	if rs != nil {
		switch name {
		case GeoFileSite:
			if v := strings.TrimSpace(rs.GeositeURL); v != "" {
				return v
			}
		case GeoFileIP:
			if v := strings.TrimSpace(rs.GeoIPURL); v != "" {
				return v
			}
		}
	}
	if name == GeoFileSite {
		return DefaultGeositeURL
	}
	return DefaultGeoIPURL
}

// downloadBudget 按测出来的速度给下载超时：40KB/s 的源下 16MB 要 7 分钟，
// 固定 5 分钟会把"明明能下完"的源判死。留一倍余量，上限 20 分钟。
func downloadBudget(kbps int64) time.Duration {
	const floor, ceil = 5 * time.Minute, 20 * time.Minute
	if kbps <= 0 {
		return floor
	}
	// 按 20MB 估（geoip.dat 约 16MB），再乘 2 留余量。
	need := time.Duration(float64(20<<20)/float64(kbps*1024)*2) * time.Second
	if need < floor {
		return floor
	}
	if need > ceil {
		return ceil
	}
	return need
}

// usableMirrors 过滤掉对这个地址根本不生效的前缀。
// 加速前缀只改写 GitHub 域名；rulesets 里要是填了别的源（jsdelivr 之类），
// 每个前缀拼出来其实还是同一个直连地址，让它们一起测速只会污染排名。
func usableMirrors(raw string) []string {
	out := make([]string, 0, len(PrewarmMirrors))
	for _, p := range PrewarmMirrors {
		if strings.TrimSpace(p) == "" {
			out = append(out, "")
			continue
		}
		m := fetchx.New(p)
		if m == nil {
			continue
		}
		if m.Rewrite(raw) == raw {
			continue
		}
		out = append(out, p)
	}
	return out
}

// probeSources 并发测速，成功且快的排前面。
func probeSources(ctx context.Context, raw string, prefixes []string, budget time.Duration) []SourceProbe {
	out := make([]SourceProbe, len(prefixes))
	var wg sync.WaitGroup
	for i, p := range prefixes {
		wg.Add(1)
		go func(i int, prefix string) {
			defer wg.Done()
			out[i] = probeOne(ctx, prefix, raw, budget)
		}(i, p)
	}
	wg.Wait()
	sort.SliceStable(out, func(a, b int) bool {
		okA, okB := out[a].Err == "", out[b].Err == ""
		if okA != okB {
			return okA
		}
		return out[a].KBps > out[b].KBps
	})
	return out
}

func probeOne(ctx context.Context, prefix, raw string, budget time.Duration) SourceProbe {
	u := fetchx.New(prefix).Rewrite(raw)
	p := SourceProbe{Prefix: prefix, Label: MirrorLabel(prefix), URL: u}
	if u == "" {
		p.Err = "地址为空"
		return p
	}
	cctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, u, nil)
	if err != nil {
		p.Err = shortErr(err)
		return p
	}
	req.Header.Set("User-Agent", version.UA())
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", probeBytes-1))
	t0 := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		p.MS = time.Since(t0).Milliseconds()
		if errors.Is(err, context.DeadlineExceeded) {
			p.Err = fmt.Sprintf("%d 秒内没有响应", int(budget.Seconds()))
		} else {
			p.Err = shortErr(err)
		}
		return p
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		p.MS = time.Since(t0).Milliseconds()
		p.Err = "HTTP " + resp.Status
		return p
	}
	n, _ := io.CopyN(io.Discard, resp.Body, probeBytes)
	p.MS = time.Since(t0).Milliseconds()
	if p.MS < 1 {
		p.MS = 1
	}
	p.Bytes = n
	if n < probeFloor {
		p.Err = fmt.Sprintf("只读到 %d 字节", n)
		return p
	}
	p.KBps = n / 1024 * 1000 / p.MS
	return p
}

// shortErr 把错误串压到一行，避免启动日志里出现一大段 URL。
// 只做换行折叠与长度截断，不动原文——截掉 URL 的协议头会得到 `Get "` 这种废串。
func shortErr(err error) string {
	if err == nil {
		return ""
	}
	s := strings.Join(strings.Fields(err.Error()), " ")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

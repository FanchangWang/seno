package rule

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"github.com/FanchangWang/seno/internal/fetchx"
	"github.com/FanchangWang/seno/internal/version"
)

// geo 数据文件：rules.yaml 里的 geosite / geoip 规则全靠它们。
// 缺了就只有"全部落到 final"一条路，所以启动时要保证它们落地。
const (
	GeoFileSite = "geosite.dat"
	GeoFileIP   = "geoip.dat"
)

type geoFile struct {
	name string
	url  func(*RuleSets) string
}

var geoFiles = []geoFile{
	{name: GeoFileSite, url: func(rs *RuleSets) string { return rs.GeositeURL }},
	{name: GeoFileIP, url: func(rs *RuleSets) string { return rs.GeoIPURL }},
}

// MissingGeoData 返回 dataDir 下缺失的数据文件名。
func MissingGeoData(dataDir string) []string {
	var out []string
	for _, f := range geoFiles {
		if _, err := os.Stat(filepath.Join(dataDir, f.name)); err != nil {
			out = append(out, f.name)
		}
	}
	return out
}

// DownloadGeoData 按 rulesets.yaml 里的 URL 下载数据文件。
// force 为真时即使已存在也重新下载；返回实际写入的文件名。
// 两个文件并发下载（串行时最坏要等两倍超时），单个失败不影响另一个，
// 错误汇总返回（调用方通常只记日志、继续启动）。
func DownloadGeoData(ctx context.Context, dataDir string, rs *RuleSets, force bool, log *slog.Logger) ([]string, error) {
	if rs == nil {
		return nil, fmt.Errorf("缺少分类清单，无法确定下载地址")
	}
	if log == nil {
		log = slog.Default()
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		wrote    []string
		firstErr error
	)
	for _, f := range geoFiles {
		dst := filepath.Join(dataDir, f.name)
		if !force {
			if _, err := os.Stat(dst); err == nil {
				continue
			}
		}
		raw := f.url(rs)
		if raw == "" {
			mu.Lock()
			if firstErr == nil {
				firstErr = fmt.Errorf("分类清单没有配置 %s 的下载地址", f.name)
			}
			mu.Unlock()
			continue
		}
		url := fetchx.Rewrite(raw)
		log.Info("下载 geo 数据", "file", f.name, "url", url)
		wg.Add(1)
		go func(name, url, dst string) {
			defer wg.Done()
			n, err := downloadFile(ctx, url, dst)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				log.Warn("geo 数据下载失败", "file", name, "err", err)
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", name, err)
				}
				return
			}
			log.Info("geo 数据已就绪", "file", name, "bytes", n)
			wrote = append(wrote, name)
		}(f.name, url, dst)
	}
	wg.Wait()
	return wrote, firstErr
}

// downloadFile 下载到 <dst>.tmp 再改名，避免中断留下半个文件被当成有效数据。
// 超时交给调用方的 ctx：启动路径上只等 20 秒，转后台时给 5 分钟。
func downloadFile(ctx context.Context, url, dst string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", version.UA())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("HTTP %s", resp.Status)
	}
	tmp := dst + fmt.Sprintf(".%d.tmp", os.Getpid())
	f, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return 0, err
	}
	if n == 0 {
		os.Remove(tmp)
		return 0, fmt.Errorf("下载内容为空")
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return 0, err
	}
	return n, nil
}

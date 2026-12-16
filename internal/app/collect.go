package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/FanchangWang/seno/internal/collector"
	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/fetchx"
	"github.com/FanchangWang/seno/internal/logx"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/source"
	"github.com/FanchangWang/seno/internal/store"
	"github.com/FanchangWang/seno/internal/version"
)

// CollectOptions 是 collect 子命令的输入。
type CollectOptions struct {
	ConfigPath  string
	SourcesPath string
	Only        string // 只跑指定来源 id
}

// runtime 把一次命令行操作需要的对象装配起来，避免每个子命令重复一遍。
type cmdEnv struct {
	cfg    *config.Config
	store  *store.Store
	pool   *pool.Pool
	logger *slog.Logger
}

func openRuntime(cfgPath string) (*cmdEnv, func(), error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, nil, err
	}
	// GitHub 加速：所有下载点（节点来源 / 手动导入）都从 fetchx 取前缀。
	fetchx.SetDefault(cfg.Fetch.GitHubMirror)
	logger, closer, err := logx.New(logx.Options{
		Level: cfg.Log.Level, Dir: cfg.Data(cfg.Log.Dir),
		MaxSizeMB: cfg.Log.MaxSizeMB, MaxFiles: cfg.Log.MaxFiles,
		Console: cfg.Log.Console,
	})
	if err != nil {
		return nil, nil, err
	}
	st, err := store.Open(cfg.Data(cfg.Storage.Path))
	if err != nil {
		if closer != nil {
			closer.Close()
		}
		return nil, nil, err
	}
	p, err := pool.Open(cfg.Data("data/nodes"), st, logger)
	if err != nil {
		st.Close()
		if closer != nil {
			closer.Close()
		}
		return nil, nil, err
	}
	cleanup := func() {
		st.Close()
		if closer != nil {
			closer.Close()
		}
	}
	return &cmdEnv{cfg: cfg, store: st, pool: p, logger: logger}, cleanup, nil
}

// Collect 拉取所有启用的来源并合并进节点池。
func Collect(ctx context.Context, opt CollectOptions) error {
	rt, cleanup, err := openRuntime(opt.ConfigPath)
	if err != nil {
		return err
	}
	defer cleanup()

	srcPath := opt.SourcesPath
	if srcPath == "" {
		srcPath = rt.cfg.Path("sources/sources.yaml")
	}
	srcFile, err := source.Load(srcPath)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 120 * time.Second}
	ran := 0
	for _, s := range srcFile.Sources {
		if opt.Only != "" && s.ID != opt.Only {
			continue
		}
		if !s.Enabled && opt.Only == "" {
			continue
		}
		ran++
		start := time.Now()
		res, err := source.Fetch(ctx, s, rt.cfg.Data("tmp"), client)
		if err != nil {
			rt.logger.Error("来源拉取失败，保留上次数据", "source", s.ID, "err", err)
			_ = rt.store.AddEvent(ctx, "error", "collect", fmt.Sprintf("%s 拉取失败: %v", s.ID, err))
			continue
		}
		// 4.7：解析出 0 个节点视为失败，不执行消失判定、不覆盖旧数据。
		if len(res.Nodes) == 0 {
			msg := fmt.Sprintf("%s 解析出 0 个节点，视为失败，保留旧数据", s.ID)
			rt.logger.Error(msg)
			_ = rt.store.AddEvent(ctx, "error", "collect", msg)
			continue
		}
		sum, err := rt.pool.Apply(ctx, res.Nodes, s.ID, s.OnMissing, res.Skipped)
		if err != nil {
			rt.logger.Error("合并节点失败", "source", s.ID, "err", err)
			continue
		}
		rt.logger.Info("采集完成", "source", s.ID, "耗时", time.Since(start).Round(time.Millisecond).String(),
			"新增", sum.Added, "更新", sum.Updated, "消失", sum.Orphaned,
			"重复", sum.Duplicate, "跳过", sum.Skipped, "失败", sum.Failed)
		_ = rt.store.AddEvent(ctx, "info", "collect",
			fmt.Sprintf("%s: %s（文件 %d）", s.ID, sum.String(), res.Files))
		for _, e := range res.Errors {
			rt.logger.Warn("采集告警", "source", s.ID, "detail", e)
		}
		if len(sum.ByReason) > 0 {
			rt.logger.Info("跳过原因", "source", s.ID, "detail", fmtReason(sum.ByReason))
		}
	}
	if ran == 0 {
		return fmt.Errorf("没有启用的来源（检查 %s）", srcPath)
	}
	return nil
}

// Import 导入一份 clash/mihomo 配置或 raw URI 文本（4.9）。
// URL 只在这里手动拉取，不做订阅与定时刷新。
func Import(ctx context.Context, cfgPath, target string) error {
	rt, cleanup, err := openRuntime(cfgPath)
	if err != nil {
		return err
	}
	defer cleanup()

	var data []byte
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		client := &http.Client{Timeout: 60 * time.Second}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fetchx.Rewrite(target), nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", version.UA())
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("HTTP %s", resp.Status)
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			return err
		}
	} else {
		data, err = os.ReadFile(target)
		if err != nil {
			return err
		}
	}

	// 先按 clash 解析；不是 YAML 配置再按 raw URI 逐行解析。
	nodes, skipped, dropped, cerr := collector.ParseClash(data, "import")
	var res *collector.Result
	if cerr != nil || len(nodes) == 0 {
		res = collector.ParseRawText(data, "import")
	} else {
		res = &collector.Result{Nodes: nodes, Skipped: skipped, DroppedKeys: dropped, Files: 1}
	}
	if len(res.Nodes) == 0 {
		return fmt.Errorf("没有解析出可用节点：%s", strings.Join(res.Errors, "; "))
	}
	sum, err := rt.pool.Apply(ctx, res.Nodes, "import", "keep", res.Skipped)
	if err != nil {
		return err
	}
	if len(res.DroppedKeys) > 0 {
		rt.logger.Info("导入只取 proxies，以下部分已丢弃", "keys", strings.Join(droppedKeys(res.DroppedKeys), ","))
	}
	fmt.Printf("导入完成：%s\n", sum.String())
	if len(sum.ByReason) > 0 {
		fmt.Printf("跳过原因：%s\n", fmtReason(sum.ByReason))
	}
	return nil
}

// PruneOrphans 删除超过保留期的 orphan 文件。
func PruneOrphans(ctx context.Context, cfgPath string, ttl time.Duration) (int, error) {
	rt, cleanup, err := openRuntime(cfgPath)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	return rt.pool.DeleteOrphans(ctx, ttl)
}

func fmtReason(m map[string]int) string {
	parts := make([]string, 0, len(m))
	for k, v := range m {
		parts = append(parts, fmt.Sprintf("%s=%d", k, v))
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

func droppedKeys(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range in {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

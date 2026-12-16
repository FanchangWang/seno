package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/fetchx"
	"github.com/FanchangWang/seno/internal/rule"
)

// GeoOptions 是 `seno geo` 的输入。
type GeoOptions struct {
	ConfigPath   string
	RuleSetsPath string
	DataDir      string
	Force        bool
}

// UpdateGeo 下载 geosite.dat / geoip.dat。默认只补缺失的文件，
// Force 为真时全部重新下载（数据过期或怀疑损坏时用）。
func UpdateGeo(ctx context.Context, opt GeoOptions) ([]string, error) {
	cfg, err := config.Load(opt.ConfigPath)
	if err != nil {
		return nil, err
	}
	// 与其它抓取点一致：GitHub 下载走配置里的加速前缀。
	fetchx.SetDefault(cfg.Fetch.GitHubMirror)

	setsPath := opt.RuleSetsPath
	if setsPath == "" {
		setsPath = cfg.Path("rules/rulesets.yaml")
	}
	rs, err := rule.LoadRuleSets(setsPath)
	if err != nil {
		return nil, fmt.Errorf("读取 rulesets.yaml: %w", err)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	dir := opt.DataDir
	if dir == "" {
		dir = cfg.Data("data")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建数据目录 %s: %w", dir, err)
	}
	return rule.DownloadGeoData(ctx, dir, rs, opt.Force, log)
}

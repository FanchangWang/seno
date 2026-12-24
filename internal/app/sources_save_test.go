package app

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/source"
)

// 面板保存订阅是整条覆盖，而 dialects 白名单在表单里没有入口。
// 覆盖时必须沿用旧值，否则"改一次拉取间隔"就把白名单清空，
// 下次采集 WalkDir 一个目录都不进，表现为解析出 0 个节点。
func TestSaveSourceKeepsDialects(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "config")
	if err := os.MkdirAll(filepath.Join(cfg, "sources"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(cfg, "sources", "sources.yaml")
	old := `version: 1
sources:
  - id: ipupdate
    type: archive
    url: https://example.com/a.zip
    path: backup/img/1/2/ipp
    interval: 6h
    enabled: false
    dialects:
      - clash.meta2
      - hysteria2
`
	if err := os.WriteFile(p, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}

	m := newSourceManager(p, filepath.Join(cfg, "tmp"), nil, slog.New(slog.NewTextHandler(os.Stderr, nil)), nil)
	// 模拟面板提交：只带表单里有的字段，没有 dialects。
	if _, err := m.SaveSource(context.Background(), source.Source{
		ID:       "ipupdate",
		Type:     "archive",
		URL:      "https://example.com/a.zip",
		Path:     "backup/img/1/2/ipp",
		Interval: config.Duration(12 * time.Hour),
		Enabled:  false,
	}); err != nil {
		t.Fatal(err)
	}

	f, err := source.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Sources) != 1 {
		t.Fatalf("来源数不对: %+v", f.Sources)
	}
	s := f.Sources[0]
	if got := s.Interval.Std(); got != 12*time.Hour {
		t.Fatalf("间隔没更新: %v", got)
	}
	if len(s.Dialects) != 2 || s.Dialects[0] != "clash.meta2" || s.Dialects[1] != "hysteria2" {
		t.Fatalf("dialects 被覆盖丢失: %v", s.Dialects)
	}
	if s.Path != "backup/img/1/2/ipp" {
		t.Fatalf("子目录丢了: %q", s.Path)
	}
}

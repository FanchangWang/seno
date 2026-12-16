package source

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// local 来源指向单个文件时要当"一行一个 URI"来解析——Web UI 的手动节点就走这条。
func TestFetchLocalFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "manual.txt")
	body := "ss://YWVzLTI1Ni1nY206cHc@1.2.3.4:443#a\ntrojan://pw@example.com:443#b\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Fetch(context.Background(), Source{ID: "manual", Type: "local", Path: p}, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Nodes) != 2 {
		t.Fatalf("节点数=%d，期望 2", len(res.Nodes))
	}
}

// Save 要先校验再落盘：id 重复时不能把坏文件写到磁盘上。
func TestSaveRejectsDuplicateID(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sources.yaml")
	if err := os.WriteFile(p, []byte("version: 1\nsources: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &File{Version: 1, Sources: []Source{
		{ID: "a", Type: "raw", URL: "https://example.com/a"},
		{ID: "a", Type: "raw", URL: "https://example.com/b"},
	}}
	if err := Save(p, f); err == nil {
		t.Fatal("重复 id 应该被拒绝")
	}
	raw, _ := os.ReadFile(p)
	if string(raw) == "" || len(f.Sources) != 2 {
		t.Fatalf("文件不应被改写: %q", raw)
	}
}

// 正常保存要能读回来，并留一份上一版 .bak。
func TestSaveRoundTripWithBackup(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sources.yaml")
	if err := os.WriteFile(p, []byte("version: 1\nsources: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &File{Version: 1, Sources: []Source{
		{ID: "sub1", Type: "raw", URL: "https://example.com/sub", Interval: 6 * 3600 * 1e9, Enabled: true},
	}}
	if err := Save(p, f); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) != 1 || got.Sources[0].ID != "sub1" || !got.Sources[0].Enabled {
		t.Fatalf("读回来的内容不对: %+v", got.Sources)
	}
	if got.Sources[0].Interval.Std().Hours() != 6 {
		t.Fatalf("间隔丢了: %v", got.Sources[0].Interval.Std())
	}
	if _, err := os.Stat(p + ".bak"); err != nil {
		t.Fatalf("应留下 .bak: %v", err)
	}
}

// archive 的 path 是"包内子目录"，必须原样保留；raw 的 path 没有意义，读进来就抹掉。
func TestValidateKeepsArchiveSubdir(t *testing.T) {
	f := &File{Version: 1, Sources: []Source{
		{ID: "zip1", Type: "archive", URL: "https://example.com/a.zip", Path: "/ipp/", Enabled: true},
		{ID: "raw1", Type: "raw", URL: "https://example.com/sub", Path: "whatever", Enabled: true},
	}}
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := f.Sources[0].Path; got != "ipp" {
		t.Fatalf("archive 的子目录应保留并去掉两端斜杠，实际 %q", got)
	}
	if got := f.Sources[1].Path; got != "" {
		t.Fatalf("raw 不该有 path，实际 %q", got)
	}
}

// 子目录里带 .. 会跳出解压目录，直接判配置错误。
func TestValidateRejectsSubdirEscape(t *testing.T) {
	f := &File{Version: 1, Sources: []Source{
		{ID: "zip1", Type: "archive", URL: "https://example.com/a.zip", Path: "../../etc", Enabled: true},
	}}
	if err := f.Validate(); err == nil {
		t.Fatal("子目录带 .. 应该被拒绝")
	}
}

package store

import (
	"context"
	"path/filepath"
	"testing"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMigrateIsIdempotent(t *testing.T) {
	s := newTestStore(t)
	path := s.path
	s.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("重复打开失败: %v", err)
	}
	defer s2.Close()
	var v int
	if err := s2.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != schemaVersion {
		t.Fatalf("user_version = %d", v)
	}
}

func TestNodeUpsertAndCount(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	n := NodeRow{ID: "ss_abc", Protocol: "shadowsocks", Source: "gitlab", Server: "1.2.3.4", Port: 8388, Enabled: true}
	if err := s.UpsertNode(ctx, n); err != nil {
		t.Fatal(err)
	}
	// 同一 id 再写一次不应产生两行，只更新字段。
	n.Port = 8389
	if err := s.UpsertNode(ctx, n); err != nil {
		t.Fatal(err)
	}
	total, enabled, err := s.CountNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || enabled != 1 {
		t.Fatalf("total=%d enabled=%d", total, enabled)
	}
	rows, err := s.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Port != 8389 {
		t.Fatalf("rows=%+v", rows)
	}
	if err := s.SetNodeEnabled(ctx, "ss_abc", false); err != nil {
		t.Fatal(err)
	}
	_, enabled, _ = s.CountNodes(ctx)
	if enabled != 0 {
		t.Fatalf("停用后 enabled=%d", enabled)
	}
	if err := s.SetNodeEnabled(ctx, "not-exist", true); err == nil {
		t.Fatal("对不存在的节点应报错")
	}
}

func TestEvents(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	for _, m := range []string{"a", "b"} {
		if err := s.AddEvent(ctx, "info", "test", m); err != nil {
			t.Fatal(err)
		}
	}
	evs, err := s.RecentEvents(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Message != "b" {
		t.Fatalf("events=%+v", evs)
	}
}

func TestPrune(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO probe_results(target, path, ts, status) VALUES('t','p',1,'OK')`); err != nil {
		t.Fatal(err)
	}
	p, _, err := s.Prune(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if p != 1 {
		t.Fatalf("pruned=%d", p)
	}
}

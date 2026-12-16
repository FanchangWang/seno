package usage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// 同一主键累加、不同主键分桶，Flush 后库里的值和内存一致。
func TestAddAggregatesByKey(t *testing.T) {
	st := newStore(t)
	a := New(st)

	a.Add("2026-12-16", "a.com", "n1", "github", 10, 100)
	a.Add("2026-12-16", "a.com", "n1", "github", 5, 50)
	a.Add("2026-12-16", "b.com", "n1", "github", 1, 2)
	if got := a.Pending(); got != 2 {
		t.Fatalf("pending keys = %d, want 2", got)
	}
	if err := a.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if got := a.Pending(); got != 0 {
		t.Fatalf("flush 后 pending = %d, want 0", got)
	}

	rows, err := st.TrafficSince(context.Background(), "2026-12-16")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	m := map[string]store.TrafficRow{}
	for _, r := range rows {
		m[r.Host] = r
	}
	if m["a.com"].Up != 15 || m["a.com"].Down != 150 {
		t.Fatalf("a.com = %+v, want up 15 down 150", m["a.com"])
	}
	if m["b.com"].Up != 1 || m["b.com"].Down != 2 {
		t.Fatalf("b.com = %+v", m["b.com"])
	}
}

// 连续两次 Flush 写同一主键，库里应该是相加而不是覆盖。
func TestFlushAccumulatesInDB(t *testing.T) {
	st := newStore(t)
	a := New(st)
	ctx := context.Background()

	a.Add("2026-12-16", "a.com", "n1", "github", 1, 10)
	if err := a.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	a.Add("2026-12-16", "a.com", "n1", "github", 2, 20)
	if err := a.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := st.TrafficSince(ctx, "2026-12-16")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Up != 3 || rows[0].Down != 30 {
		t.Fatalf("rows = %+v, want 1 row up 3 down 30", rows)
	}
}

// 0 字节连接不入表：握手失败不该占统计行。
func TestAddSkipsEmpty(t *testing.T) {
	a := New(nil)
	a.Add("2026-12-16", "a.com", "n1", "github", 0, 0)
	if got := a.Pending(); got != 0 {
		t.Fatalf("pending = %d, want 0", got)
	}
}

// AddConn 按连接开始时刻归日，跨零点的连接算开始那天。
func TestAddConnUsesStartDay(t *testing.T) {
	st := newStore(t)
	a := New(st)
	start := time.Date(2026, 12, 15, 23, 59, 0, 0, time.Local)
	a.AddConn(start, "a.com", "n1", "github", 1, 1)
	if err := a.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := st.TrafficSince(context.Background(), "2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Day != "2026-12-15" {
		t.Fatalf("rows = %+v, want day 2026-12-15", rows)
	}
}

// 没有库时 Add 仍然工作（只累加在内存里），Flush 不报错。
func TestNilStore(t *testing.T) {
	a := New(nil)
	a.Add("2026-12-16", "a.com", "n1", "github", 1, 1)
	if err := a.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if a.Pending() != 1 {
		t.Fatalf("无库时 Flush 不应清空内存")
	}
}

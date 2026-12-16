package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/store"
)

func newUsageStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func callUsage(t *testing.T, s *Server, query string) (int, trafficResp) {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/usage"+query, nil)
	s.handleUsage(w, r)
	var resp trafficResp
	if w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v (%s)", err, w.Body.String())
		}
	}
	return w.Code, resp
}

func TestUsageAggregatesAndFillsDays(t *testing.T) {
	st := newUsageStore(t)
	ctx := context.Background()
	today := time.Now().Format("2006-01-02")
	yday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")

	err := st.AddTraffic(ctx, []store.TrafficRow{
		{Day: today, Host: "a.com", Node: "n1", Target: "github", Up: 10, Down: 100},
		{Day: today, Host: "b.com", Node: "n1", Target: "github", Up: 1, Down: 9},
		{Day: today, Host: "c.com", Node: "", Target: "", Up: 5, Down: 5},
		{Day: yday, Host: "a.com", Node: "n2", Target: "ytb", Up: 100, Down: 1000},
	})
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	s := &Server{d: Deps{Store: st}}
	code, resp := callUsage(t, s, "?range=week")
	if code != 200 {
		t.Fatalf("code = %d", code)
	}
	if resp.Days != 7 || len(resp.Daily) != 7 {
		t.Fatalf("days = %d, daily = %d, want 7/7", resp.Days, len(resp.Daily))
	}
	if resp.Total != 10+100+1+9+5+5+100+1000 {
		t.Fatalf("total = %d", resp.Total)
	}
	// 直连（node 为空）要单独归到 direct，不能消失在节点榜里。
	found := false
	for _, n := range resp.Nodes {
		if n.Key == "direct" && n.Total == 10 {
			found = true
		}
	}
	if !found {
		t.Fatalf("nodes = %+v, want direct/10", resp.Nodes)
	}
	// 节点榜按总量降序：n2 1100 > n1 120 > direct 10。
	if len(resp.Nodes) != 3 || resp.Nodes[0].Key != "n2" {
		t.Fatalf("nodes order = %+v", resp.Nodes)
	}
	// 目标为空归到 "—"。
	if len(resp.Targets) != 3 {
		t.Fatalf("targets = %+v", resp.Targets)
	}
	// 昨天的数据在周视图里，日视图里没有。
	_, day := callUsage(t, s, "?range=day")
	if day.Days != 1 || len(day.Daily) != 1 {
		t.Fatalf("day view days = %d daily = %d", day.Days, len(day.Daily))
	}
	if day.Total != 130 {
		t.Fatalf("day total = %d, want 130", day.Total)
	}
}

func TestUsageRejectsBadRange(t *testing.T) {
	st := newUsageStore(t)
	s := &Server{d: Deps{Store: st}}
	if code, _ := callUsage(t, s, "?range=year"); code != 400 {
		t.Fatalf("code = %d, want 400", code)
	}
}

func TestUsageHostTopN(t *testing.T) {
	st := newUsageStore(t)
	today := time.Now().Format("2006-01-02")
	var rows []store.TrafficRow
	for i := 0; i < hostTopN+5; i++ {
		rows = append(rows, store.TrafficRow{
			Day: today, Host: string(rune('a'+i)) + ".com", Node: "n1", Target: "github",
			Up: 1, Down: int64(i + 1),
		})
	}
	if err := st.AddTraffic(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	s := &Server{d: Deps{Store: st}}
	_, resp := callUsage(t, s, "?range=day")
	if len(resp.Hosts) != hostTopN {
		t.Fatalf("hosts = %d, want %d", len(resp.Hosts), hostTopN)
	}
}

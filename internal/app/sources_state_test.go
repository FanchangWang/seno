package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/source"
	"github.com/FanchangWang/seno/internal/store"
)

// setupSourceManager 造一个只有一条来源的最小配置，返回管理器与配置文件路径。
func setupSourceManager(t *testing.T, yaml string, direct func(context.Context, string, string) (net.Conn, error)) (*sourceManager, string) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "config")
	if err := os.MkdirAll(filepath.Join(cfg, "sources"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(cfg, "sources", "sources.yaml")
	if err := os.WriteFile(p, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	m := newSourceManager(p, filepath.Join(cfg, "tmp"), nil, slog.New(slog.NewTextHandler(os.Stderr, nil)), direct)
	return m, p
}

const oneSourceYAML = `version: 1
sources:
  - id: sub
    type: raw
    url: http://127.0.0.1:1/sub
    interval: 6h
    enabled: true
`

// 拉取失败不能把上一次成功的结果抹成"0 个节点"：数据本来就没动，
// 页面该显示"这轮失败，上次成功时是 22 个"，而不是"节点全没了"。
func TestRefreshFailureKeepsLastSuccess(t *testing.T) {
	m, _ := setupSourceManager(t, oneSourceYAML, nil)
	lastOK := time.Now().Add(-time.Hour).Round(time.Second)
	m.set(source.State{ID: "sub", Type: "raw", LastOK: true, Nodes: 22, LastOKAt: &lastOK})

	// 127.0.0.1:1 必然连不上，走的是失败分支。
	if _, err := m.Refresh(context.Background(), "sub"); err != nil {
		t.Fatalf("单条来源失败不该让整轮报错: %v", err)
	}

	list := m.List()
	if len(list) != 1 {
		t.Fatalf("来源数不对: %+v", list)
	}
	st := list[0]
	if !st.LastOK || st.Nodes != 22 {
		t.Fatalf("失败后上次成功的结果被清掉了: last_ok=%v nodes=%d", st.LastOK, st.Nodes)
	}
	if st.LastOKAt == nil || !st.LastOKAt.Equal(lastOK) {
		t.Fatalf("上次成功时间丢了: %v", st.LastOKAt)
	}
	if st.LastErr == "" {
		t.Fatal("本轮失败没记下来，页面看不出这轮出过错")
	}
	if !strings.Contains(st.LastMsg, "拉取失败") {
		t.Fatalf("本轮结果文案不对: %q", st.LastMsg)
	}
}

// 勾了直连就必须用打绕行标记的拨号器：用一条会报错的桩拨号器，
// 错误能传到 LastErr 才说明请求真的走了这条链路，而不是悄悄退回普通链路。
func TestSourceDirectUsesBypassDialer(t *testing.T) {
	stubErr := errors.New("stub-direct-dial")
	dialed := false
	dial := func(context.Context, string, string) (net.Conn, error) {
		dialed = true
		return nil, stubErr
	}
	m, _ := setupSourceManager(t, `version: 1
sources:
  - id: sub
    type: raw
    url: http://example.invalid/sub
    interval: 6h
    enabled: true
    direct: true
`, dial)

	if _, err := m.Refresh(context.Background(), "sub"); err != nil {
		t.Fatalf("单条来源失败不该让整轮报错: %v", err)
	}
	if !dialed {
		t.Fatal("勾了直连却没走绕行拨号器")
	}
	if got := m.List()[0]; !strings.Contains(got.LastErr, stubErr.Error()) {
		t.Fatalf("直连失败原因没记下来: %q", got.LastErr)
	}
	if !m.List()[0].Direct {
		t.Fatal("List 没把配置里的 direct 带出去")
	}
}

// 重启后到首轮拉取之间池里的节点还在，来源状态却是空的：
// 用池里的归属把数量补上，页面才不会把"还没拉"说成"失败 / 0 个节点"。
// 成功标记与成功时间不能跟着补——那等于替进程编一次成功。
func TestSeedFillsNodesFromPool(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := filepath.Join(t.TempDir(), "config")
	if err := os.MkdirAll(filepath.Join(cfg, "sources"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfg, "sources", "sources.yaml")
	if err := os.WriteFile(cfgPath, []byte(oneSourceYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(cfg, "data", "seno.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := pool.Open(filepath.Join(cfg, "nodes"), st, logger)
	if err != nil {
		t.Fatal(err)
	}
	nodes := []model.Node{
		{ID: "n1", Protocol: "ss", Server: "1.1.1.1", Port: 8388, Source: "sub"},
		{ID: "n2", Protocol: "ss", Server: "2.2.2.2", Port: 8388, Source: "sub"},
		{ID: "n3", Protocol: "ss", Server: "3.3.3.3", Port: 8388, Source: "other"},
	}
	if _, err := p.Apply(ctx, nodes, "sub", "keep", nil); err != nil {
		t.Fatal(err)
	}

	m := newSourceManager(cfgPath, filepath.Join(cfg, "tmp"), p, logger, nil)
	m.seed()
	got := m.List()
	if len(got) != 1 {
		t.Fatalf("来源数不对: %+v", got)
	}
	if got[0].Nodes != 2 {
		t.Fatalf("没按来源归属回填数量: nodes=%d（只该算 sub 的 2 个）", got[0].Nodes)
	}
	if got[0].LastOK || got[0].LastOKAt != nil {
		t.Fatalf("回填把成功标记也编上了: last_ok=%v last_ok_at=%v", got[0].LastOK, got[0].LastOKAt)
	}
	if got[0].LastErr != "" || got[0].LastRun != nil {
		t.Fatalf("没拉过却留下了本轮结果: err=%q last_run=%v", got[0].LastErr, got[0].LastRun)
	}

	// 已经有真实状态的来源一律不动，否则一次 seed 就能把刚拉到的结果盖回旧数量。
	runAt := time.Now().Add(-time.Minute)
	m.set(source.State{ID: "sub", LastOK: true, Nodes: 9, LastRun: &runAt})
	m.seed()
	if again := m.List()[0]; again.Nodes != 9 || !again.LastOK {
		t.Fatalf("seed 覆盖了已有的真实状态: nodes=%d last_ok=%v", again.Nodes, again.LastOK)
	}
}

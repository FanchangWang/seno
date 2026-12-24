package app

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/source"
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

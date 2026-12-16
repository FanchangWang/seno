package pool

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/collector"
	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/store"
)

func newPool(t *testing.T) (*Pool, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "nodes")
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p, err := Open(dir, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p, dir
}

func node(server string) model.Node {
	n := model.Node{
		Protocol: model.ProtoSS, Server: server, Port: 443,
		Method: "aes-256-gcm", Password: "pw", Source: "src",
	}
	n.Normalize()
	n.ComputeID()
	return n
}

func TestApplyAddsAndDedupes(t *testing.T) {
	p, dir := newPool(t)
	ctx := context.Background()

	// 身份键含 server：同一套密码/端口的两个入口是两台机器，必须都入库；
	// 同一个 server 重复出现才按重复计数。
	a := node("a.com")
	b := node("b.com")
	sum, err := p.Apply(ctx, []model.Node{a, b, a}, "src", "prune", nil)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Added != 2 || sum.Duplicate != 1 {
		t.Fatalf("summary=%+v", sum)
	}
	if p.Len() != 2 {
		t.Fatalf("池内节点数=%d", p.Len())
	}
	// 文件必须落在 nodes/shadowsocks/<id>.json
	files, _ := os.ReadDir(filepath.Join(dir, "shadowsocks"))
	if len(files) != 2 {
		t.Fatalf("磁盘文件数=%d", len(files))
	}
}

func TestApplyPreservesUserFields(t *testing.T) {
	p, _ := newPool(t)
	ctx := context.Background()
	n := node("a.com")
	if _, err := p.Apply(ctx, []model.Node{n}, "src", "prune", nil); err != nil {
		t.Fatal(err)
	}
	// 用户手动禁用
	got, _ := p.Get(n.ID)
	off := false
	got.Enabled = &off
	got.Tags = []string{"manual-tag"}
	if err := p.write(got); err != nil {
		t.Fatal(err)
	}

	// 再来一次采集，参数不变
	if _, err := p.Apply(ctx, []model.Node{n}, "src", "prune", nil); err != nil {
		t.Fatal(err)
	}
	got2, _ := p.Get(n.ID)
	if got2.Enabled == nil || *got2.Enabled {
		t.Fatal("采集覆盖了用户的 enabled=false")
	}
	if len(got2.Tags) != 1 {
		t.Fatal("采集覆盖了用户 tags")
	}
	if len(p.Active()) != 0 {
		t.Fatal("禁用节点不应出现在 Active 里")
	}
}

func TestOrphanLifecycle(t *testing.T) {
	p, _ := newPool(t)
	ctx := context.Background()
	n := node("a.com")
	if _, err := p.Apply(ctx, []model.Node{n}, "src", "prune", nil); err != nil {
		t.Fatal(err)
	}
	// 下一次采集换成另一个节点，旧的应标记 orphan 并下线
	other := node("c.com")
	other.Password = "other"
	other.ComputeID()
	sum, err := p.Apply(ctx, []model.Node{other}, "src", "prune", nil)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Orphaned != 1 {
		t.Fatalf("orphaned=%d", sum.Orphaned)
	}
	old, ok := p.Get(n.ID)
	if !ok || old.Status != "orphan" {
		t.Fatal("旧节点未标记 orphan")
	}
	if len(p.Active()) != 1 {
		t.Fatal("orphan 仍留在 Active 中")
	}

	// ttl=0 时立即删除
	old.LastSeen = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if err := p.write(old); err != nil {
		t.Fatal(err)
	}
	n2, err := p.DeleteOrphans(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if n2 != 1 {
		t.Fatalf("deleted=%d", n2)
	}
	if _, ok := p.Get(n.ID); ok {
		t.Fatal("orphan 文件未删除")
	}
}

func TestOnMissingKeep(t *testing.T) {
	p, _ := newPool(t)
	ctx := context.Background()
	n := node("a.com")
	if _, err := p.Apply(ctx, []model.Node{n}, "src", "keep", nil); err != nil {
		t.Fatal(err)
	}
	other := node("c.com")
	other.Password = "other"
	other.ComputeID()
	sum, err := p.Apply(ctx, []model.Node{other}, "src", "keep", nil)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Orphaned != 0 {
		t.Fatal("on_missing=keep 不应标记 orphan")
	}
	if len(p.Active()) != 2 {
		t.Fatalf("active=%d", len(p.Active()))
	}
}

func TestApplyRecordsSkipped(t *testing.T) {
	p, _ := newPool(t)
	sum, err := p.Apply(context.Background(), []model.Node{node("a.com")}, "src", "keep",
		map[collector.SkipReason]int{collector.SkipProtocol: 3})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Skipped != 3 || sum.ByReason["unsupported_protocol"] != 3 {
		t.Fatalf("summary=%+v", sum)
	}
}

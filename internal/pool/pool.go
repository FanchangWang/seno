// Package pool 维护内存节点池与磁盘上的单节点文件（需求 3.2 / 4.6）。
// 采集结果先按身份键去重，再原子写文件，最后同步 SQLite 索引。
package pool

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/collector"
	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/store"
)

type Pool struct {
	dir   string
	st    *store.Store
	log   *slog.Logger
	mu    sync.RWMutex
	nodes map[string]*model.Node
}

func Open(dir string, st *store.Store, log *slog.Logger) (*Pool, error) {
	if log == nil {
		log = slog.Default()
	}
	p := &Pool{dir: dir, st: st, log: log, nodes: map[string]*model.Node{}}
	if err := p.LoadAll(); err != nil {
		return nil, err
	}
	return p, nil
}

// LoadAll 扫描 nodes/<protocol>/*.json 重建内存池。
func (p *Pool) LoadAll() error {
	if err := os.MkdirAll(p.dir, 0o755); err != nil {
		return err
	}
	protos, err := os.ReadDir(p.dir)
	if err != nil {
		return err
	}
	loaded := 0
	for _, pe := range protos {
		if !pe.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(p.dir, pe.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			full := filepath.Join(p.dir, pe.Name(), f.Name())
			raw, err := os.ReadFile(full)
			if err != nil {
				p.log.Warn("读取节点文件失败", "file", full, "err", err)
				continue
			}
			var n model.Node
			if err := json.Unmarshal(raw, &n); err != nil {
				p.log.Warn("节点文件 JSON 损坏，已跳过", "file", full, "err", err)
				continue
			}
			if n.ID == "" {
				n.ComputeID()
			}
			p.nodes[n.ID] = &n
			loaded++
		}
	}
	// 文件是节点配置的权威来源（需求 3.2）：启动时把磁盘状态同步进 SQLite，
	// 否则 /api/nodes 与 status 的计数会和实际参与选路的节点数不一致。
	ctx := context.Background()
	for _, n := range p.List() {
		p.index(ctx, n)
	}
	p.log.Info("节点池已加载", "nodes", loaded)
	return nil
}

func (p *Pool) Get(id string) (*model.Node, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	n, ok := p.nodes[id]
	return n, ok
}

func (p *Pool) List() []*model.Node {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*model.Node, 0, len(p.nodes))
	for _, n := range p.nodes {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Active 返回可参与选路的节点：启用且不是 orphan。
func (p *Pool) Active() []*model.Node {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []*model.Node
	for _, n := range p.nodes {
		if n.Status == "orphan" || (n.Enabled != nil && !*n.Enabled) {
			continue
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (p *Pool) Len() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.nodes)
}

// SetEnabled 修改节点的启用状态，同时落盘与更新索引。
// 文件是权威来源，API 的修改必须写回文件，否则重启后会回滚。
func (p *Pool) SetEnabled(ctx context.Context, id string, enabled bool) error {
	p.mu.Lock()
	n, ok := p.nodes[id]
	if !ok {
		p.mu.Unlock()
		return fmt.Errorf("节点不存在: %s", id)
	}
	v := enabled
	n.Enabled = &v
	p.mu.Unlock()

	if err := p.write(n); err != nil {
		return err
	}
	p.index(ctx, n)
	return nil
}

// Summary 是 4.8 要求的摘要。
type Summary struct {
	Added     int            `json:"added"`
	Updated   int            `json:"updated"`
	Unchanged int            `json:"unchanged"`
	Orphaned  int            `json:"orphaned"`
	Duplicate int            `json:"duplicate"`
	Skipped   int            `json:"skipped"`
	Failed    int            `json:"failed"`
	ByReason  map[string]int `json:"by_reason,omitempty"`
}

func (s Summary) String() string {
	return fmt.Sprintf("新增 %d / 更新 %d / 无变化 %d / 消失 %d / 重复 %d / 跳过 %d / 失败 %d",
		s.Added, s.Updated, s.Unchanged, s.Orphaned, s.Duplicate, s.Skipped, s.Failed)
}

// Apply 合并一次采集结果。
// onMissing: keep=只更新最后出现时间；prune=标记 orphan 并立即下线。
func (p *Pool) Apply(ctx context.Context, nodes []model.Node, source, onMissing string, skipped map[collector.SkipReason]int) (Summary, error) {
	sum := Summary{ByReason: map[string]int{}}
	for k, v := range skipped {
		sum.ByReason[string(k)] += v
		sum.Skipped += v
	}
	if onMissing == "" {
		onMissing = "keep"
	}

	seen := make(map[string]struct{}, len(nodes))
	for i := range nodes {
		n := nodes[i]
		if n.Status == "" {
			n.Status = "alive"
		}
		n.LastSeen = time.Now().UTC().Format(time.RFC3339)
		if _, dup := seen[n.ID]; dup {
			sum.Duplicate++
			continue
		}
		seen[n.ID] = struct{}{}

		p.mu.RLock()
		old := p.nodes[n.ID]
		p.mu.RUnlock()

		if old != nil {
			// 保留用户字段与首次创建时间；entries 取并集。
			// source 记录首个发现的来源（4.5），避免 import 覆盖掉采集来源、破坏 orphan 判定。
			n.CreatedAt = old.CreatedAt
			n.Enabled = old.Enabled
			n.Source = old.Source
			if len(old.Tags) > 0 {
				n.Tags = old.Tags
			}
			for _, e := range old.Entries {
				if !containsStr(n.Entries, e) && e != n.Server {
					n.Entries = append(n.Entries, e)
				}
			}
			if old.Protocol == n.Protocol && sameConfig(old, &n) && old.Status != "orphan" {
				// 参数没变化，只更新 last_seen，不重写文件。
				p.mu.Lock()
				old.LastSeen = n.LastSeen
				p.mu.Unlock()
				sum.Unchanged++
				continue
			}
			if err := p.write(&n); err != nil {
				sum.Failed++
				continue
			}
			p.mu.Lock()
			p.nodes[n.ID] = &n
			p.mu.Unlock()
			sum.Updated++
		} else {
			if err := p.write(&n); err != nil {
				sum.Failed++
				p.log.Warn("写节点文件失败", "id", n.ID, "err", err)
				continue
			}
			p.mu.Lock()
			p.nodes[n.ID] = &n
			p.mu.Unlock()
			sum.Added++
		}
		p.index(ctx, &n)
	}

	// 消失判定：只针对本次来源，且必须是成功采集（有 ≥1 个节点）才执行。
	if onMissing == "prune" && len(nodes) > 0 {
		for _, n := range p.List() {
			if n.Source != source || n.Status == "orphan" {
				continue
			}
			if _, ok := seen[n.ID]; ok {
				continue
			}
			// Status 是会被 API 与探测并发读的字段：List() 给出的是池里的活指针，
			// 这里不持锁直接写就成了数据竞争，必须按 SetEnabled 的方式先占锁。
			p.mu.Lock()
			n.Status = "orphan"
			p.mu.Unlock()
			if err := p.write(n); err != nil {
				sum.Failed++
				continue
			}
			sum.Orphaned++
		}
	}
	return sum, nil
}

// DeleteOrphans 删除 orphan 超过 ttl 的节点文件与索引（4.6：7 天）。
func (p *Pool) DeleteOrphans(ctx context.Context, ttl time.Duration) (int, error) {
	cutoff := time.Now().Add(-ttl)
	deleted := 0
	for _, n := range p.List() {
		if n.Status != "orphan" || n.Source == "manual" {
			continue
		}
		ts, err := time.Parse(time.RFC3339, n.LastSeen)
		if err != nil || ts.After(cutoff) {
			continue
		}
		if err := p.remove(n); err != nil {
			return deleted, err
		}
		if p.st != nil {
			_ = p.st.DeleteNode(ctx, n.ID)
		}
		deleted++
	}
	return deleted, nil
}

func (p *Pool) write(n *model.Node) error {
	if n.Enabled == nil {
		t := true
		n.Enabled = &t
	}
	dir := filepath.Join(p.dir, model.IDFile(n.Protocol))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	final := filepath.Join(dir, n.ID+".json")
	tmp := final + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, final) // 原子替换，避免半截文件被下一次启动读到
}

func (p *Pool) remove(n *model.Node) error {
	final := filepath.Join(p.dir, model.IDFile(n.Protocol), n.ID+".json")
	if err := os.Remove(final); err != nil && !os.IsNotExist(err) {
		return err
	}
	p.mu.Lock()
	delete(p.nodes, n.ID)
	p.mu.Unlock()
	return nil
}

func (p *Pool) index(ctx context.Context, n *model.Node) {
	if p.st == nil {
		return
	}
	enabled := n.Enabled == nil || *n.Enabled
	if n.Status == "orphan" {
		enabled = false
	}
	if err := p.st.UpsertNode(ctx, store.NodeRow{
		ID: n.ID, Protocol: n.Protocol, Source: n.Source,
		Server: n.Server, Port: n.Port, Enabled: enabled,
	}); err != nil {
		p.log.Warn("更新节点索引失败", "id", n.ID, "err", err)
	}
}

// sameConfig 判断两个节点的连接参数是否一致（忽略 last_seen/status 这类运行态字段）。
func sameConfig(a, b *model.Node) bool {
	x, _ := json.Marshal(cfgView(a))
	y, _ := json.Marshal(cfgView(b))
	return string(x) == string(y)
}

func cfgView(n *model.Node) map[string]any {
	return map[string]any{
		"server": n.Server, "port": n.Port, "method": n.Method, "password": n.Password,
		"uuid": n.UUID, "alter_id": n.AlterID, "security": n.Security, "flow": n.Flow,
		"ssr_protocol": n.SSRProtocol, "ssr_protocol_param": n.SSRProtocolParam,
		"ssr_obfs": n.SSRObfs, "ssr_obfs_param": n.SSRObfsParam,
		"plugin": n.Plugin, "transport": n.Transport, "tls": n.TLS,
		"psk": n.PSK, "version": n.Version, "obfs": n.Obfs, "obfs_host": n.ObfsHost,
		"username": n.Username, "multiplexing": n.Multiplexing,
		"auth": n.Auth, "auth_str": n.AuthStr, "sni": n.SNI,
		"up_mbps": n.UpMbps, "down_mbps": n.DownMbps, "alpn": n.ALPN,
	}
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

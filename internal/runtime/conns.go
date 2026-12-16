package runtime

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ConnInfo 是一条真实代理连接的快照：谁、走了哪条路径、持续多久、传了多少。
// Web UI 的"连接"页直接消费它；`closed=true` 表示已结束。
type ConnInfo struct {
	ID     string    `json:"id"`
	Host   string    `json:"host"`
	Node   string    `json:"node"`
	Rule   string    `json:"rule,omitempty"`
	Target string    `json:"target,omitempty"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end,omitempty"`
	Up     int64     `json:"up"`
	Down   int64     `json:"down"`
	Closed bool      `json:"closed"`
}

// TrafficPoint 是一秒的上下行字节数（不是速率换算，UI 自行除以间隔）。
type TrafficPoint struct {
	At   int64 `json:"at"`
	Up   int64 `json:"up"`
	Down int64 `json:"down"`
}

const (
	connHistSize    = 512
	trafficRingSize = 300
)

type connTrack struct {
	mu     sync.Mutex
	seq    atomic.Uint64
	active map[string]*trackedConn
	hist   []ConnInfo
	next   int
	n      int
	rate   []TrafficPoint

	// sink 在连接结束时被调用一次（拿着字节数），流量日聚合靠它。
	sink func(ConnInfo)

	up   atomic.Int64
	down atomic.Int64
}

func newConnTrack() *connTrack {
	return &connTrack{
		active: map[string]*trackedConn{},
		hist:   make([]ConnInfo, connHistSize),
	}
}

// add 注册一条连接并返回包装后的 conn；调用方负责 Close。
func (t *connTrack) add(c net.Conn, info ConnInfo) *trackedConn {
	id := fmt.Sprintf("c%x", t.seq.Add(1))
	info.ID = id
	info.Start = time.Now()
	tc := &trackedConn{Conn: c, track: t, info: info}
	t.mu.Lock()
	t.active[id] = tc
	t.mu.Unlock()
	return tc
}

func (t *connTrack) finish(tc *trackedConn) {
	info := tc.info
	info.Up = tc.up.Load()
	info.Down = tc.down.Load()
	info.End = time.Now()
	info.Closed = true

	t.mu.Lock()
	delete(t.active, info.ID)
	t.hist[t.next] = info
	t.next = (t.next + 1) % len(t.hist)
	if t.n < len(t.hist) {
		t.n++
	}
	sink := t.sink
	t.mu.Unlock()
	// 只有真正传过字节的连接才值得进统计，0 字节的多半是握手失败。
	if sink != nil && (info.Up > 0 || info.Down > 0) {
		sink(info)
	}
}

// closeConn 断开一条活跃连接，返回是否存在。
func (t *connTrack) closeConn(id string) bool {
	t.mu.Lock()
	tc := t.active[id]
	t.mu.Unlock()
	if tc == nil {
		return false
	}
	_ = tc.Close()
	return true
}

// list 返回按开始时间倒序的连接；includeClosed 为假时只返回活跃连接。
// host 非空时只保留域名包含它的连接（大小写不敏感），用于"查某个站走了哪条路径"。
func (t *connTrack) list(limit int, includeClosed bool, host string) []ConnInfo {
	if limit <= 0 {
		limit = 100
	}
	if limit > connHistSize {
		limit = connHistSize
	}
	t.mu.Lock()
	out := make([]ConnInfo, 0, len(t.active)+limit)
	for _, tc := range t.active {
		info := tc.info
		info.Up = tc.up.Load()
		info.Down = tc.down.Load()
		out = append(out, info)
	}
	if includeClosed {
		for i := 0; i < t.n && len(out) < limit+len(t.active); i++ {
			idx := (t.next - 1 - i + len(t.hist)) % len(t.hist)
			out = append(out, t.hist[idx])
		}
	}
	t.mu.Unlock()

	sort.Slice(out, func(i, j int) bool { return out[i].Start.After(out[j].Start) })
	if host != "" {
		needle := strings.ToLower(host)
		kept := out[:0]
		for _, c := range out {
			if strings.Contains(strings.ToLower(c.Host), needle) {
				kept = append(kept, c)
			}
		}
		out = kept
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// traffic 返回最近 window 秒的采样点（不足时返回已有的）。
func (t *connTrack) traffic(window int) []TrafficPoint {
	if window <= 0 || window > trafficRingSize {
		window = 60
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.rate) == 0 {
		return []TrafficPoint{}
	}
	from := len(t.rate) - window
	if from < 0 {
		from = 0
	}
	out := make([]TrafficPoint, len(t.rate)-from)
	copy(out, t.rate[from:])
	return out
}

// sample 每秒记录一次总流量增量，供 UI 画速率。
func (t *connTrack) sample(ctx context.Context) {
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	var lastUp, lastDown int64
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tk.C:
			up, down := t.up.Load(), t.down.Load()
			t.mu.Lock()
			t.rate = append(t.rate, TrafficPoint{At: now.Unix(), Up: up - lastUp, Down: down - lastDown})
			if len(t.rate) > trafficRingSize {
				t.rate = t.rate[len(t.rate)-trafficRingSize:]
			}
			t.mu.Unlock()
			lastUp, lastDown = up, down
		}
	}
}

// closeAll 在进程退出时结束仍活跃的连接，保证历史里能看到结束时间。
func (t *connTrack) closeAll() {
	t.mu.Lock()
	all := make([]*trackedConn, 0, len(t.active))
	for _, tc := range t.active {
		all = append(all, tc)
	}
	t.mu.Unlock()
	for _, tc := range all {
		_ = tc.Close()
	}
}

// trackedConn 在读写时累计字节；Close 只回填一次，避免重复入历史。
type trackedConn struct {
	net.Conn
	track *connTrack
	info  ConnInfo
	once  sync.Once
	up    atomic.Int64
	down  atomic.Int64
}

func (c *trackedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.down.Add(int64(n))
		c.track.down.Add(int64(n))
	}
	return n, err
}

func (c *trackedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.up.Add(int64(n))
		c.track.up.Add(int64(n))
	}
	return n, err
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { c.track.finish(c) })
	return err
}

// CloseWrite 透传给底层连接：入站要能半关上游，非 CONNECT 的 HTTP 转发
// 才能按"客户端断开"及时收尾。
func (c *trackedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

// Connections 返回连接列表（Web UI 用）。
func (s *Server) Connections(limit int, includeClosed bool, host string) []ConnInfo {
	if s == nil || s.conns == nil {
		return nil
	}
	return s.conns.list(limit, includeClosed, host)
}

// CloseConn 断开指定连接。
func (s *Server) CloseConn(id string) bool {
	if s == nil || s.conns == nil {
		return false
	}
	return s.conns.closeConn(id)
}

// Traffic 返回最近 window 秒的流量采样。
func (s *Server) Traffic(window int) []TrafficPoint {
	if s == nil || s.conns == nil {
		return nil
	}
	return s.conns.traffic(window)
}

// SetUsageSink 设置连接结束时的回调（流量日聚合用）。传 nil 取消。
// 在连接关闭的路径上同步调用，实现必须立刻返回，不要阻塞。
func (s *Server) SetUsageSink(fn func(ConnInfo)) {
	if s == nil || s.conns == nil {
		return
	}
	s.conns.mu.Lock()
	s.conns.sink = fn
	s.conns.mu.Unlock()
}

// track 把出站 conn 包装成可计数、可断开的连接；node 为 "direct" 表示直连。
func (s *Server) track(c net.Conn, host string, ruleName, target, node string) net.Conn {
	if s == nil || s.conns == nil {
		return c
	}
	info := ConnInfo{Host: host, Node: node, Rule: ruleName, Target: target}
	return s.conns.add(c, info)
}

// 连接跟踪与访问日志共用同一条"真实连接"的语义，这里把它挂到 Server 上：
// 由 New 初始化，Serve 启动采样，Close 收尾。
func (s *Server) startConnSampler(ctx context.Context) {
	if s.conns != nil {
		go s.conns.sample(ctx)
	}
}

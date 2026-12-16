package runtime

import (
	"strings"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/rule"
)

// RouteHit 是一次真实连接的选路结果，用来回答"某个域名刚才走了哪个节点"。
//
// 环形缓冲保留最近 512 条；日志只在某 host 的节点（或失败原因）发生变化时打一条，
// 否则一个页面几十条连接会把 info 日志刷满。
type RouteHit struct {
	Host   string    `json:"host"`
	Rule   string    `json:"rule,omitempty"`
	Action string    `json:"action,omitempty"` // direct / any / 目标名
	Target string    `json:"target,omitempty"`
	Node   string    `json:"node,omitempty"`
	OK     bool      `json:"ok"`
	Err    string    `json:"err,omitempty"`
	At     time.Time `json:"at"`
}

const (
	routeRingSize  = 512
	routeHostLimit = 4096
	routeErrLimit  = 200
)

// routeLog 保存最近若干条选路记录（环形），以及"每个 host 上次用的节点"。
type routeLog struct {
	mu   sync.Mutex
	buf  []RouteHit
	next int // 下一条写入位置
	n    int // 已写入条数（上限 len(buf)）
	last map[string]string
}

func newRouteLog() *routeLog {
	return &routeLog{
		buf:  make([]RouteHit, routeRingSize),
		last: map[string]string{},
	}
}

// add 写入一条记录；返回该 host 的节点（或失败原因）是否发生了变化。
// 变化时才值得打一条日志，否则一个页面几十条连接会把日志刷满。
func (l *routeLog) add(h RouteHit) bool {
	h.Host = normalizeRouteHost(h.Host)
	key := h.Node
	if !h.OK {
		key = "!" + h.Err
	}

	l.mu.Lock()
	changed := l.last[h.Host] != key
	if changed {
		// 域名数量无法预估，超过上限直接清空重建，避免长期运行内存缓慢增长。
		if len(l.last) >= routeHostLimit {
			l.last = map[string]string{}
		}
		l.last[h.Host] = key
	}
	l.buf[l.next] = h
	l.next = (l.next + 1) % len(l.buf)
	if l.n < len(l.buf) {
		l.n++
	}
	l.mu.Unlock()
	return changed
}

// list 返回最近 limit 条记录（最新在前）；host 非空时只返回该域名的记录。
func (l *routeLog) list(host string, limit int) []RouteHit {
	if limit <= 0 {
		limit = 50
	}
	if limit > len(l.buf) {
		limit = len(l.buf)
	}
	// 空 host 表示不过滤；normalizeRouteHost 会把空串变成占位符，必须先判断。
	if strings.TrimSpace(host) != "" {
		host = normalizeRouteHost(host)
	} else {
		host = ""
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	n := l.n
	out := make([]RouteHit, 0, limit)
	for i := 1; i <= n && len(out) < limit; i++ {
		idx := (l.next - i + len(l.buf)) % len(l.buf)
		h := l.buf[idx]
		if host != "" && h.Host != host {
			continue
		}
		out = append(out, h)
	}
	return out
}

func normalizeRouteHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimSuffix(h, ".")
	if h == "" {
		return "-"
	}
	return h
}

// RouteHits 返回最近的真实连接选路记录，供 API / CLI 排查。
func (s *Server) RouteHits(host string, limit int) []RouteHit {
	if s == nil || s.routes == nil {
		return nil
	}
	return s.routes.list(host, limit)
}

// hit 落一条记录，并在节点变化时打日志（info 成功、warn 失败）。
// 开启 log.access 时逐条访问日志由 accessLog 输出，这里不再重复。
func (s *Server) hit(h RouteHit) {
	if s == nil || s.routes == nil {
		return
	}
	h.At = time.Now()
	if r := []rune(h.Err); len(r) > routeErrLimit {
		h.Err = string(r[:routeErrLimit]) + "…"
	}
	if !s.routes.add(h) || s.access.Load() {
		return
	}
	if h.OK {
		s.log.Info("选路命中", "host", h.Host, "node", h.Node, "target", h.Target, "rule", h.Rule)
		return
	}
	s.log.Warn("选路失败", "host", h.Host, "target", h.Target, "err", h.Err)
}

// accessLog 输出逐条连接日志：host → 规则/目标/节点，以及建连耗时。
// 只在 log.access 开启时输出，避免普通浏览就把日志刷满。
func (s *Server) accessLog(host string, d *rule.Decision, node string, err error, start time.Time) {
	if s == nil || !s.access.Load() {
		return
	}
	if node == "" {
		node = "-"
	}
	args := []any{"host", host, "node", node, "ok", err == nil, "ms", time.Since(start).Milliseconds()}
	if d != nil {
		args = append(args, "rule", d.Rule, "action", d.Action)
		if d.Target != "" {
			args = append(args, "target", d.Target)
		}
	}
	if err != nil {
		args = append(args, "err", err.Error())
	}
	s.log.Info("连接", args...)
}

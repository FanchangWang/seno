// Package usage 把连接结束时的字节数累加成"天 × 域名 × 节点 × 目标"的日聚合。
//
// 一条连接一结束就往 SQLite 写一行是不现实的：一天几千次请求，写放大明显。
// 这里先在内存里按主键合并，每 30 秒（或攒够 400 个主键）批量落盘一次。
// 进程被 kill 时最多丢 30 秒的增量，对"日/周/月消耗"这个粒度没有影响。
package usage

import (
	"context"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/store"
)

// 落盘节奏：eMMC 上写一次几百行比每连接写一次便宜得多。
const (
	flushEvery = 30 * time.Second
	flushKeys  = 400
)

// key 是聚合主键。
type key struct {
	day    string
	host   string
	node   string
	target string
}

// Aggregator 是内存累加器。零值不可用，用 New。
type Aggregator struct {
	mu sync.Mutex
	m  map[key]*store.TrafficRow
	st *store.Store
}

// New 创建累加器；st 为 nil 时只做内存累加（单测与无库模式）。
func New(st *store.Store) *Aggregator {
	return &Aggregator{m: make(map[key]*store.TrafficRow), st: st}
}

// Add 累加一条连接的实际字节数。day 由调用方给出，便于测试固定日期。
func (a *Aggregator) Add(day, host, node, target string, up, down int64) {
	if a == nil || (up == 0 && down == 0) {
		return
	}
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}
	k := key{day: day, host: host, node: node, target: target}
	a.mu.Lock()
	row := a.m[k]
	if row == nil {
		row = &store.TrafficRow{Day: day, Host: host, Node: node, Target: target}
		a.m[k] = row
	}
	row.Up += up
	row.Down += down
	over := len(a.m) >= flushKeys
	a.mu.Unlock()
	if over {
		_ = a.Flush(context.Background())
	}
}

// AddConn 是给 runtime 回调用的糖：按连接开始时刻归日。
// 跨零点的连接记在开始那天，避免一次长连接被拆成两天的残片。
func (a *Aggregator) AddConn(start time.Time, host, node, target string, up, down int64) {
	a.Add(start.Format("2006-01-02"), host, node, target, up, down)
}

// Flush 把内存里的增量写进库。没有库或没有数据时直接返回。
func (a *Aggregator) Flush(ctx context.Context) error {
	if a == nil || a.st == nil {
		return nil
	}
	a.mu.Lock()
	if len(a.m) == 0 {
		a.mu.Unlock()
		return nil
	}
	batch := make([]store.TrafficRow, 0, len(a.m))
	for _, r := range a.m {
		batch = append(batch, *r)
	}
	a.m = make(map[key]*store.TrafficRow)
	a.mu.Unlock()

	if err := a.st.AddTraffic(ctx, batch); err != nil {
		// 写失败就把这批塞回去，别把流量丢了；下次 Flush 再试。
		a.mu.Lock()
		for i := range batch {
			r := batch[i]
			k := key{day: r.Day, host: r.Host, node: r.Node, target: r.Target}
			if cur := a.m[k]; cur != nil {
				cur.Up += r.Up
				cur.Down += r.Down
			} else {
				a.m[k] = &r
			}
		}
		a.mu.Unlock()
		return err
	}
	return nil
}

// Run 起后台定时落盘，ctx 结束时再刷一次。
func (a *Aggregator) Run(ctx context.Context) {
	if a == nil || a.st == nil {
		return
	}
	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = a.Flush(context.Background())
			return
		case <-t.C:
			_ = a.Flush(ctx)
		}
	}
}

// Pending 返回还没落盘的主键数（诊断用）。
func (a *Aggregator) Pending() int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.m)
}

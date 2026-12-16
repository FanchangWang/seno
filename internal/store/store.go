// Package store 封装 SQLite 持久层。
// 表结构见需求 3.9：nodes/paths/probe_results/selections/tasks/events。
// 建库用 PRAGMA user_version 做版本号，后续阶段只递增，不做回滚。
package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // 纯 Go 实现，交叉编译到 armv7 不需要 cgo
)

const schemaVersion = 3

type Store struct {
	db   *sql.DB
	path string
}

// Open 打开（必要时创建）数据库，并执行迁移。
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create data dir: %w", err)
		}
	}
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// 单进程、低并发场景，限制连接数可以避免 SQLITE_BUSY 抖动。
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) migrate() error {
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v >= schemaVersion {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS nodes (
			id TEXT PRIMARY KEY,
			protocol TEXT NOT NULL,
			source TEXT NOT NULL DEFAULT '',
			server TEXT NOT NULL DEFAULT '',
			port INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_nodes_protocol ON nodes(protocol)`,
		`CREATE INDEX IF NOT EXISTS idx_nodes_source ON nodes(source)`,

		`CREATE TABLE IF NOT EXISTS paths (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			node_id TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_paths_node ON paths(node_id)`,

		`CREATE TABLE IF NOT EXISTS probe_results (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			target TEXT NOT NULL,
			path TEXT NOT NULL,
			ts INTEGER NOT NULL,
			status TEXT NOT NULL,
			http_code INTEGER NOT NULL DEFAULT 0,
			ttf_ms REAL NOT NULL DEFAULT 0,
			bytes INTEGER NOT NULL DEFAULT 0,
			elapsed_ms REAL NOT NULL DEFAULT 0,
			speed_bps REAL NOT NULL DEFAULT 0,
			reason TEXT NOT NULL DEFAULT '',
			region TEXT NOT NULL DEFAULT '',
			region_name TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_probe_ts ON probe_results(ts)`,
		`CREATE INDEX IF NOT EXISTS idx_probe_target_ts ON probe_results(target, ts)`,

		`CREATE TABLE IF NOT EXISTS selections (
			target TEXT PRIMARY KEY,
			path TEXT NOT NULL,
			chosen_at INTEGER NOT NULL,
			reason TEXT NOT NULL DEFAULT ''
		)`,

		`CREATE TABLE IF NOT EXISTS tasks (
			name TEXT PRIMARY KEY,
			last_run INTEGER NOT NULL DEFAULT 0,
			last_result TEXT NOT NULL DEFAULT '',
			next_run INTEGER NOT NULL DEFAULT 0
		)`,

		`CREATE TABLE IF NOT EXISTS events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			ts INTEGER NOT NULL,
			level TEXT NOT NULL,
			kind TEXT NOT NULL,
			message TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_events_ts ON events(ts)`,

		// v3：按天 × 域名 × 节点 × 目标 聚合的真实代理流量。连接粒度太细（一次
		// 请求一行，一天上万行），统计只需要天粒度汇总，所以连接一结束就把字节
		// 数累加进这一行的同一主键上。
		`CREATE TABLE IF NOT EXISTS traffic_daily (
			day TEXT NOT NULL,
			host TEXT NOT NULL DEFAULT '',
			node TEXT NOT NULL DEFAULT '',
			target TEXT NOT NULL DEFAULT '',
			up INTEGER NOT NULL DEFAULT 0,
			down INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (day, host, node, target)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_traffic_day ON traffic_daily(day)`,
	}
	for _, q := range stmts {
		if _, err := tx.Exec(q); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	// v1 时代的库建表时还没有 region 两列。CREATE TABLE IF NOT EXISTS 不会给旧表
	// 加列，所以这里按实际列探测补一次，而不是靠 schemaVersion 顺序假设。
	for _, col := range []string{"region", "region_name"} {
		has, err := hasColumn(tx, "probe_results", col)
		if err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
		if !has {
			if _, err := tx.Exec(`ALTER TABLE probe_results ADD COLUMN ` + col + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return fmt.Errorf("migrate: %w", err)
			}
		}
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- events ----

type Event struct {
	ID      int64  `json:"id"`
	TS      int64  `json:"ts"`
	Level   string `json:"level"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

func (s *Store) AddEvent(ctx context.Context, level, kind, msg string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO events(ts, level, kind, message) VALUES(?,?,?,?)`,
		time.Now().Unix(), level, kind, msg)
	return err
}

func (s *Store) RecentEvents(ctx context.Context, limit int) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, ts, level, kind, message FROM events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.TS, &e.Level, &e.Kind, &e.Message); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- 探测结果 ----

// ProbeRow 是 probe_results 的一行。
type ProbeRow struct {
	Target   string
	Path     string
	TS       int64
	Status   string
	HTTPCode int
	TTFB     float64
	Bytes    int64
	Elapsed  float64
	Speed    float64
	Reason   string
	// Region / RegionName 是地区判定的结果（Gemini 会给 "Shiraz, Fars Province, Iran"
	// 这种原话），要和结论一起落库，否则重启后目标页"出口"列会变空。
	Region     string
	RegionName string
}

// AddProbeResult 写入一条探测结论。
func (s *Store) AddProbeResult(ctx context.Context, r ProbeRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO probe_results(target, path, ts, status, http_code, ttf_ms, bytes, elapsed_ms, speed_bps, reason, region, region_name)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.Target, r.Path, r.TS, r.Status, r.HTTPCode, r.TTFB, r.Bytes, r.Elapsed, r.Speed, r.Reason, r.Region, r.RegionName)
	return err
}

// RecentProbeResults 按时间倒序返回最近结论，供 status 与排障使用。
func (s *Store) RecentProbeResults(ctx context.Context, target string, limit int) ([]ProbeRow, error) {
	q := `SELECT target, path, ts, status, http_code, ttf_ms, bytes, elapsed_ms, speed_bps, reason, region, region_name
	      FROM probe_results`
	args := []any{}
	if target != "" {
		q += ` WHERE target = ?`
		args = append(args, target)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProbeRow
	for rows.Next() {
		var r ProbeRow
		if err := rows.Scan(&r.Target, &r.Path, &r.TS, &r.Status, &r.HTTPCode,
			&r.TTFB, &r.Bytes, &r.Elapsed, &r.Speed, &r.Reason, &r.Region, &r.RegionName); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestProbeResults 返回每个 (target, path) 的最新一条结论。
// 进程启动时用它恢复上一轮的探测结论，避免重启后所有路径都变成"没有结论"。
func (s *Store) LatestProbeResults(ctx context.Context) ([]ProbeRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT target, path, ts, status, http_code, ttf_ms, bytes, elapsed_ms, speed_bps, reason, region, region_name
		 FROM probe_results
		 WHERE id IN (SELECT MAX(id) FROM probe_results GROUP BY target, path)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProbeRow
	for rows.Next() {
		var r ProbeRow
		if err := rows.Scan(&r.Target, &r.Path, &r.TS, &r.Status, &r.HTTPCode,
			&r.TTFB, &r.Bytes, &r.Elapsed, &r.Speed, &r.Reason, &r.Region, &r.RegionName); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- nodes 索引 ----

type NodeRow struct {
	ID        string `json:"id"`
	Protocol  string `json:"protocol"`
	Source    string `json:"source"`
	Server    string `json:"server"`
	Port      int    `json:"port"`
	Enabled   bool   `json:"enabled"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

func (s *Store) UpsertNode(ctx context.Context, n NodeRow) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `INSERT INTO nodes(id, protocol, source, server, port, enabled, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			protocol=excluded.protocol, source=excluded.source, server=excluded.server,
			port=excluded.port, enabled=excluded.enabled, updated_at=excluded.updated_at`,
		n.ID, n.Protocol, n.Source, n.Server, n.Port, boolInt(n.Enabled), now, now)
	return err
}

func (s *Store) ListNodes(ctx context.Context) ([]NodeRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, protocol, source, server, port, enabled, created_at, updated_at
		FROM nodes ORDER BY protocol, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NodeRow
	for rows.Next() {
		var n NodeRow
		var en int
		if err := rows.Scan(&n.ID, &n.Protocol, &n.Source, &n.Server, &n.Port, &en, &n.CreatedAt, &n.UpdatedAt); err != nil {
			return nil, err
		}
		n.Enabled = en != 0
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) CountNodes(ctx context.Context) (total, enabled int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(enabled),0) FROM nodes`).Scan(&total, &enabled)
	return
}

func (s *Store) SetNodeEnabled(ctx context.Context, id string, enabled bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE nodes SET enabled=?, updated_at=? WHERE id=?`,
		boolInt(enabled), time.Now().Unix(), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("node %s 不存在", id)
	}
	return nil
}

func (s *Store) DeleteNode(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM nodes WHERE id=?`, id)
	return err
}

// Prune 清理超过保留期的探测历史与事件，返回删除行数。
// retentionDays <= 0 时一条都不删：这个值来自设置页，0 意味着"算出来的 cutoff
// 是现在"，真删下去整个库当场清空，宁可这次不清理也不能把数据抹了。
func (s *Store) Prune(ctx context.Context, retentionDays int) (probes, events int64, err error) {
	if retentionDays <= 0 {
		return 0, 0, nil
	}
	cut := time.Now().AddDate(0, 0, -retentionDays).Unix()
	r1, err := s.db.ExecContext(ctx, `DELETE FROM probe_results WHERE ts < ?`, cut)
	if err != nil {
		return 0, 0, err
	}
	probes, _ = r1.RowsAffected()
	r2, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE ts < ?`, cut)
	if err != nil {
		return probes, 0, err
	}
	events, _ = r2.RowsAffected()
	// 流量按天的文本日期比较，直接删掉早于保留期的整天。
	// 这里不跟 probe/events 的 retentionDays 走：日聚合一天最多几百行，留一年
	// 也就几 MB，而"近 30 天消耗"必须能查到 30 天前——按 7 天清会把月视图清空。
	dayCut := time.Now().AddDate(0, 0, -trafficRetentionDays).Format("2006-01-02")
	_, _ = s.db.ExecContext(ctx, `DELETE FROM traffic_daily WHERE day < ?`, dayCut)
	return probes, events, nil
}

// trafficRetentionDays 是流量日聚合的保留天数（约 13 个月）。
const trafficRetentionDays = 400

// hasColumn 查表里有没有这一列：PRAGMA table_info 每行是 (cid, name, type, ...)。
func hasColumn(tx *sql.Tx, table, col string) (bool, error) {
	rows, err := tx.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

// ---- traffic ----

// TrafficRow 是一天的流量聚合：同一天里同样的 (host, node, target) 只有一行。
type TrafficRow struct {
	Day    string `json:"day"`
	Host   string `json:"host"`
	Node   string `json:"node"`
	Target string `json:"target"`
	Up     int64  `json:"up"`
	Down   int64  `json:"down"`
}

// AddTraffic 把一批增量累加进日聚合表（同一主键就相加）。
func (s *Store) AddTraffic(ctx context.Context, rows []TrafficRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO traffic_daily(day, host, node, target, up, down)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(day, host, node, target) DO UPDATE SET up = up + excluded.up, down = down + excluded.down`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx, r.Day, r.Host, r.Node, r.Target, r.Up, r.Down); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// TrafficSince 取 since 当天（含）之后的所有日聚合行，日期按 YYYY-MM-DD 比较。
func (s *Store) TrafficSince(ctx context.Context, since string) ([]TrafficRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT day, host, node, target, up, down FROM traffic_daily WHERE day >= ? ORDER BY day`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrafficRow
	for rows.Next() {
		var r TrafficRow
		if err := rows.Scan(&r.Day, &r.Host, &r.Node, &r.Target, &r.Up, &r.Down); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

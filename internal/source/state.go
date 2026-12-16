package source

import "time"

// State 是"节点来源"页的一行：来源的静态配置 + 上一次刷新的结果。
//
// 放在 source 包而不是 app/api，是为了让两层共用同一份结构：
// app 负责产出，api 负责序列化，中间不需要再转一次。
type State struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	URL       string `json:"url,omitempty"`
	Path      string `json:"path,omitempty"`
	Interval  string `json:"interval,omitempty"`
	OnMissing string `json:"on_missing"`
	Enabled   bool   `json:"enabled"`
	// LastRun 用指针：time.Time 是结构体，omitempty 对它无效，零值会序列化成 0001-01-01，
	// 前端拿到之后会当成"刚跑过"，所以没跑过就干脆不输出。
	LastRun *time.Time `json:"last_run,omitempty"`
	LastMsg string     `json:"last_msg,omitempty"`
	LastOK  bool       `json:"last_ok"`
	// Nodes 是上一次刷新解析出的节点数，0 表示还没刷新过。
	Nodes int `json:"nodes"`
}

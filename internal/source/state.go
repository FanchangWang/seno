package source

import "time"

// State 是"节点来源"页的一行：来源的静态配置 + 刷新结果。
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
	// Direct 表示这条来源绕过内置代理直连。
	Direct bool `json:"direct"`
	// LastRun 用指针：time.Time 是结构体，omitempty 对它无效，零值会序列化成 0001-01-01，
	// 前端拿到之后会当成"刚跑过"，所以没跑过就干脆不输出。
	LastRun *time.Time `json:"last_run,omitempty"`
	LastMsg string     `json:"last_msg,omitempty"`
	// LastOK / Nodes 只描述"最近一次成功"的结果：这一轮失败了也不清空，
	// 否则页面看起来像"节点全没了"，实际池里还好好的（失败时数据本来就没动）。
	LastOK bool `json:"last_ok"`
	// LastOKAt 是最近一次成功的时间。和 LastRun（最近一次尝试的时间）分开，
	// 因为失败时用户真正想知道的是"现有这份数据是什么时候的"。
	LastOKAt *time.Time `json:"last_ok_at,omitempty"`
	// Nodes 是最近一次成功解析出的节点数，0 表示还没成功过。
	Nodes int `json:"nodes"`
	// LastErr 只记这一轮失败的原因，成功后清空。空表示最近一轮没失败。
	LastErr string `json:"last_err,omitempty"`
}

// 流量统计接口（阶段十七）：按节点 / 目标 / 域名看日、周、月消耗。
//
// 只读 traffic_daily 的日聚合，不做配额、不做告警——用户明确说"配额拦截不需要"。
package api

import (
	"net/http"
	"sort"
	"strings"
	"time"
)

// trafficStat 是聚合结果的一行。
type trafficStat struct {
	Key   string `json:"key"`
	Up    int64  `json:"up"`
	Down  int64  `json:"down"`
	Total int64  `json:"total"`
}

// trafficResp 是 GET /api/usage 的返回。
type trafficResp struct {
	Range   string        `json:"range"` // day / week / month
	Since   string        `json:"since"` // 统计起始日（含）
	Until   string        `json:"until"` // 今天
	Days    int           `json:"days"`  // 覆盖天数，前端画"近 N 天"时用
	Up      int64         `json:"up"`
	Down    int64         `json:"down"`
	Total   int64         `json:"total"`
	Nodes   []trafficStat `json:"nodes"`
	Targets []trafficStat `json:"targets"`
	Hosts   []trafficStat `json:"hosts"`
	Daily   []dailyStat   `json:"daily"`
}

// dailyStat 是逐日汇总，给页面顶部的柱/折线用。
type dailyStat struct {
	Day   string `json:"day"`
	Up    int64  `json:"up"`
	Down  int64  `json:"down"`
	Total int64  `json:"total"`
}

// hostTopN 限制域名列表长度：一天几千个域名，全返回既没人看也吃内存。
const hostTopN = 30

// handleUsage 汇总 [since, today] 的日聚合。
//
// range=day 只算今天，week 算含今天在内的 7 天，month 算 30 天。
// 用"含今天在内的 N 天"而不是自然周/自然月：使用者问的是"最近一周用了多少"，
// 自然月在月初第一天会给出一个几乎空白的页面。
func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	if s.d.Store == nil {
		writeErr(w, http.StatusNotImplemented, "存储未初始化")
		return
	}
	rng := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("range")))
	days := 1
	switch rng {
	case "", "day":
		rng, days = "day", 1
	case "week":
		days = 7
	case "month":
		days = 30
	default:
		writeErr(w, http.StatusBadRequest, "range 只能是 day / week / month")
		return
	}

	now := time.Now()
	today := now.Format("2006-01-02")
	since := now.AddDate(0, 0, -(days - 1)).Format("2006-01-02")

	rows, err := s.d.Store.TrafficSince(r.Context(), since)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	resp := trafficResp{Range: rng, Since: since, Until: today, Days: days}
	byNode := map[string]*trafficStat{}
	byTarget := map[string]*trafficStat{}
	byHost := map[string]*trafficStat{}
	byDay := map[string]*trafficStat{}
	for _, r := range rows {
		resp.Up += r.Up
		resp.Down += r.Down
		// 直连没有节点 id，统计里单独归到"直连"，否则这些流量会在节点榜上消失。
		nodeKey := r.Node
		if nodeKey == "" {
			nodeKey = "direct"
		}
		targetKey := r.Target
		if targetKey == "" {
			targetKey = "—"
		}
		hostKey := r.Host
		if hostKey == "" {
			hostKey = "—"
		}
		acc(byNode, nodeKey, r.Up, r.Down)
		acc(byTarget, targetKey, r.Up, r.Down)
		acc(byHost, hostKey, r.Up, r.Down)
		acc(byDay, r.Day, r.Up, r.Down)
	}
	resp.Total = resp.Up + resp.Down
	resp.Nodes = topN(byNode, 0)
	resp.Targets = topN(byTarget, 0)
	resp.Hosts = topN(byHost, hostTopN)
	for _, d := range fillDays(byDay, since, days) {
		resp.Daily = append(resp.Daily, dailyStat{Day: d.key, Up: d.up, Down: d.down, Total: d.up + d.down})
	}
	writeJSON(w, http.StatusOK, resp)
}

func acc(m map[string]*trafficStat, k string, up, down int64) {
	st := m[k]
	if st == nil {
		st = &trafficStat{Key: k}
		m[k] = st
	}
	st.Up += up
	st.Down += down
	st.Total = st.Up + st.Down
}

// topN 按总量降序；n<=0 表示不截断。
func topN(m map[string]*trafficStat, n int) []trafficStat {
	out := make([]trafficStat, 0, len(m))
	for _, v := range m {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Total != out[j].Total {
			return out[i].Total > out[j].Total
		}
		return out[i].Key < out[j].Key
	})
	if n > 0 && len(out) > n {
		out = out[:n]
	}
	return out
}

type dayPoint struct {
	key  string
	up   int64
	down int64
}

// fillDays 补齐区间内的空白天：页面画柱状图时缺天会让柱子挤在一起。
func fillDays(m map[string]*trafficStat, since string, days int) []dayPoint {
	start, err := time.Parse("2006-01-02", since)
	if err != nil {
		return nil
	}
	out := make([]dayPoint, 0, days)
	for i := 0; i < days; i++ {
		k := start.AddDate(0, 0, i).Format("2006-01-02")
		p := dayPoint{key: k}
		if st := m[k]; st != nil {
			p.up, p.down = st.Up, st.Down
		}
		out = append(out, p)
	}
	return out
}

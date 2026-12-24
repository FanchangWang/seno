// 页面告警横幅的数据来源（阶段十五）。
//
// 只做"打开面板就能看见"的横幅，不做推送、不发 webhook：用户明确说过不要。
// 判定都是"看一眼现有状态就能得出"，不额外探测、不额外存储。
package app

import (
	"fmt"
	"sort"
	"strings"

	"github.com/FanchangWang/seno/internal/api"
	"github.com/FanchangWang/seno/internal/pool"
	"github.com/FanchangWang/seno/internal/probe"
	"github.com/FanchangWang/seno/internal/source"
)

// buildAlerts 把三处状态拼成人能直接读懂的一屏：
// 节点池（有没有节点）、目标统计（有没有可用路径）、来源刷新（订阅拉没拉到）。
//
// warming 为 true 表示还在启动预热（节点还没探测完）：这时候池子空、目标全失败都是
// 过程状态而不是故障，不要拿红横幅指着用户说"你什么都没配"。
//
// 顺序上 bad 在前、warn 在后；同级按稳定顺序输出，避免前端每轮刷新时横幅跳来跳去。
func buildAlerts(p *pool.Pool, sched *probe.Scheduler, sources func() []source.State, paused, warming bool) []api.Alert {
	var out []api.Alert
	if p != nil && p.Len() == 0 && !warming {
		out = append(out, api.Alert{
			Level:  "warn",
			Title:  "节点池里还没有节点",
			Detail: "所有流量都会直连。在「节点列表 → 来源」里添加订阅，或直接手动贴几条节点。",
		})
	}

	if sched != nil {
		stats := sched.Snapshot()
		var total int
		deadNames := make([]string, 0, len(stats))
		for name, st := range stats {
			// 还没跑过（Total=0）的目标不参与判定，否则刚启动就会误报一片。
			if st.Total == 0 {
				continue
			}
			total++
			if st.Pass == 0 {
				deadNames = append(deadNames, name)
			}
		}
		if total > 0 && len(deadNames) == total && !warming {
			sort.Strings(deadNames)
			out = append(out, api.Alert{
				Level:  "bad",
				Title:  "所有目标都没有可用节点",
				Detail: "全部目标上一轮 0 条路径通过（" + strings.Join(deadNames, " / ") + "）。节点本身不可用，或这条线路访问不了检测地址。",
			})
		}
		if paused {
			out = append(out, api.Alert{
				Level:  "warn",
				Title:  "周期探测已暂停",
				Detail: "内存低于软阈值，为避免把机器拖进 swap 已暂停定时探测；手动「立即探测」仍可用。",
			})
		}
	}

	if sources != nil {
		for _, s := range sources() {
			// 看的是"最近一轮"（LastErr），不是"有没有成功过"：上一轮成功过、
			// 这轮 429 了，节点还在但不能当没事发生——降成"本轮失败"提示即可。
			if !s.Enabled || s.LastRun == nil || s.LastErr == "" {
				continue
			}
			title := fmt.Sprintf("来源 %s 拉取失败", s.ID)
			detail := s.LastMsg
			// 判断"数据还在不在"看节点数，不看 LastOK：重启后还没成功拉过，
			// 但池里那批节点是上一轮进程留下的，横幅不该说得像节点全没了。
			if s.LastOK || s.Nodes > 0 {
				title = fmt.Sprintf("来源 %s 本轮拉取失败", s.ID)
				detail = fmt.Sprintf("仍在用上次拉到的数据（%d 个节点）：%s", s.Nodes, s.LastErr)
			} else if detail == "" {
				detail = "最近一次拉取失败"
			}
			out = append(out, api.Alert{Level: "warn", Title: title, Detail: detail})
		}
	}
	return out
}

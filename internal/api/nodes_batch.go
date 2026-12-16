// 节点列表的批量操作（阶段十六）。
//
// 之前只能一行一行点：28 个节点要让一半停用就得点 14 次。这里把"选中一批 →
// 启用 / 停用 / 立即探测"做成一个接口，前端只负责收集 id。
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/rule"
)

// batchMaxIDs 是一次批量的上限。再多就该走"全部重探"或调度器自然重跑，
// 一口气排几百个探测只会把队列堵死。
const batchMaxIDs = 200

// batchProbeParallel 是批量探测的并发度。小主机核少、内存紧，
// 和调度器的周期探测抢资源没好处，压到 4 条同时跑。
const batchProbeParallel = 4

type batchBody struct {
	IDs    []string `json:"ids"`
	Action string   `json:"action"`
	Target string   `json:"target"`
}

// handleNodesBatch 批量启用 / 停用 / 探测。
//
// 启停是同步的（只是改库与内存），返回成功条数；
// 探测是异步的（单条最长 90s），接口立刻返回"已排队 N 条"，结果由页面轮询刷新。
func (s *Server) handleNodesBatch(w http.ResponseWriter, r *http.Request) {
	var b batchBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if len(b.IDs) == 0 {
		writeErr(w, http.StatusBadRequest, "没有选中任何节点")
		return
	}
	if len(b.IDs) > batchMaxIDs {
		writeErr(w, http.StatusBadRequest, "一次最多 "+itoa(batchMaxIDs)+" 个节点")
		return
	}

	switch b.Action {
	case "enable", "disable":
		on := b.Action == "enable"
		ok, fail := 0, 0
		var firstErr string
		for _, id := range b.IDs {
			var err error
			if s.d.Pool != nil {
				err = s.d.Pool.SetEnabled(r.Context(), id, on)
			} else if s.d.Store != nil {
				err = s.d.Store.SetNodeEnabled(r.Context(), id, on)
			}
			if err != nil {
				fail++
				if firstErr == "" {
					firstErr = err.Error()
				}
				continue
			}
			ok++
		}
		resp := map[string]any{"action": b.Action, "ok": ok, "failed": fail}
		if firstErr != "" {
			resp["error"] = firstErr
		}
		writeJSON(w, http.StatusOK, resp)
	case "probe":
		if s.d.Prober == nil {
			writeErr(w, http.StatusNotImplemented, "探测器未初始化")
			return
		}
		target := b.Target
		if target == "" {
			target = rule.DefaultTarget
		}
		ids := append([]string(nil), b.IDs...)
		// 用后台 ctx：请求断开不该把已经排上的探测取消掉。
		go func() {
			sem := make(chan struct{}, batchProbeParallel)
			var wg sync.WaitGroup
			for _, id := range ids {
				wg.Add(1)
				sem <- struct{}{}
				go func(id string) {
					defer wg.Done()
					defer func() { <-sem }()
					ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
					defer cancel()
					_, _ = s.d.Prober.ProbeNode(ctx, target, id)
				}(id)
			}
			wg.Wait()
		}()
		writeJSON(w, http.StatusOK, map[string]any{
			"action": "probe", "queued": len(ids), "target": target,
		})
	default:
		writeErr(w, http.StatusBadRequest, "action 只能是 enable / disable / probe")
	}
}

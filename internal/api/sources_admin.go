// 订阅源与手动节点的写接口（阶段十四）。
//
// 以前"来源"页是只读的，加一条订阅得手工编辑 sources.yaml 再重启；这里把它补成
// 增删改齐全：写盘走 source.Save（先校验再 rename，留 .bak），成功即重挂周期任务。
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/source"
)

// 来源 id 会出现在调度任务名与日志里，限制成小写字母数字加下划线/短横，
// 顺便挡掉 "../xx" 这种想借 id 跳目录的写法。
var sourceIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

type sourceBody struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	URL       string          `json:"url"`
	Path      string          `json:"path"`
	Interval  config.Duration `json:"interval"`
	Enabled   *bool           `json:"enabled"`
	OnMissing string          `json:"on_missing"`
	// Direct 是"绕过内置代理直连"；不传等于 false，也就是按内置规则分流。
	Direct bool `json:"direct"`
}

// Alert 是页面顶部横幅的一条。Level 只有 bad / warn：
// bad 表示"现在这样跑不对"，warn 表示"能用但该处理"。
type Alert struct {
	Level  string `json:"level"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
}

// handleAlerts 返回当前该在页面上提示的告警。空数组表示一切正常。
func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	if s.d.Alerts == nil {
		writeJSON(w, http.StatusOK, map[string]any{"alerts": []Alert{}})
		return
	}
	list := s.d.Alerts()
	if list == nil {
		list = []Alert{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": list})
}

// handleSourceSave 新增或按 id 覆盖一条订阅源。
func (s *Server) handleSourceSave(w http.ResponseWriter, r *http.Request) {
	if s.d.SaveSource == nil {
		writeErr(w, http.StatusNotImplemented, "来源管理未接入")
		return
	}
	var b sourceBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	b.ID = strings.TrimSpace(b.ID)
	if !sourceIDRe.MatchString(b.ID) {
		writeErr(w, http.StatusBadRequest, "id 只能用小写字母、数字、下划线和短横（1-32 位）")
		return
	}
	if b.Type == "" {
		b.Type = "raw"
	}
	switch b.Type {
	case "raw", "archive":
		u, err := url.Parse(strings.TrimSpace(b.URL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			writeErr(w, http.StatusBadRequest, "订阅地址必须是 http(s) 链接")
			return
		}
		if b.Type == "raw" {
			// raw 是一个订阅地址对应一份文件，没有"包内子目录"这回事。
			b.Path = ""
			break
		}
		// archive 的 path 是包内子目录：仓库根目录常混着历史归档，
		// 不限定就会把旧节点一起拉进池里。
		p := strings.Trim(strings.ReplaceAll(strings.TrimSpace(b.Path), "\\", "/"), "/")
		if strings.Contains(p, "..") {
			writeErr(w, http.StatusBadRequest, "包内子目录不能包含 ..")
			return
		}
		b.Path = p
	case "local":
		if strings.TrimSpace(b.Path) == "" {
			writeErr(w, http.StatusBadRequest, "local 来源需要 path")
			return
		}
		b.URL = ""
	default:
		writeErr(w, http.StatusBadRequest, "type 只能是 raw / archive / local")
		return
	}
	every := b.Interval.Std()
	if every < 0 {
		writeErr(w, http.StatusBadRequest, "间隔不能是负数")
		return
	}
	if every > 0 && every < time.Minute {
		writeErr(w, http.StatusBadRequest, "间隔至少 1m，否则会一直拉")
		return
	}
	enabled := true
	if b.Enabled != nil {
		enabled = *b.Enabled
	}
	if b.OnMissing == "" {
		b.OnMissing = "keep"
	}
	if b.OnMissing != "keep" && b.OnMissing != "prune" {
		writeErr(w, http.StatusBadRequest, "on_missing 只能是 keep / prune")
		return
	}
	msg, err := s.d.SaveSource(r.Context(), source.Source{
		ID: b.ID, Type: b.Type, URL: strings.TrimSpace(b.URL), Path: strings.TrimSpace(b.Path),
		Interval: b.Interval, Enabled: enabled, OnMissing: b.OnMissing, Direct: b.Direct,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true, "id": b.ID, "message": msg})
}

// handleSourceDelete 删掉一条来源（手动节点那条不许删，清空内容即可）。
func (s *Server) handleSourceDelete(w http.ResponseWriter, r *http.Request) {
	if s.d.DeleteSource == nil {
		writeErr(w, http.StatusNotImplemented, "来源管理未接入")
		return
	}
	id := r.PathValue("id")
	if err := s.d.DeleteSource(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// handleManualGet 返回手动节点正文与当前能解析出的节点数。
func (s *Server) handleManualGet(w http.ResponseWriter, r *http.Request) {
	if s.d.ManualNodes == nil {
		writeErr(w, http.StatusNotImplemented, "手动节点未接入")
		return
	}
	text, nodes := s.d.ManualNodes()
	writeJSON(w, http.StatusOK, map[string]any{"text": text, "nodes": nodes})
}

// handleManualSave 保存手动节点正文：先解析，一条都解析不出来就拒绝。
func (s *Server) handleManualSave(w http.ResponseWriter, r *http.Request) {
	if s.d.SaveManual == nil {
		writeErr(w, http.StatusNotImplemented, "手动节点未接入")
		return
	}
	var b struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&b); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	nodes, msg, err := s.d.SaveManual(r.Context(), b.Text)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"saved": true, "nodes": nodes, "message": fmt.Sprintf("解析出 %d 个节点，%s", nodes, msg),
	})
}

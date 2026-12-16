package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/FanchangWang/seno/internal/checks"
	"github.com/FanchangWang/seno/internal/collector"
	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/doctor"
	"github.com/FanchangWang/seno/internal/fetchx"
	"github.com/FanchangWang/seno/internal/rule"
	"github.com/FanchangWang/seno/internal/store"
	"github.com/FanchangWang/seno/internal/version"
	"gopkg.in/yaml.v3"
)

// ---- 连接与流量 ----

func (s *Server) handleConnections(w http.ResponseWriter, r *http.Request) {
	if s.d.Connections == nil {
		writeErr(w, http.StatusNotImplemented, "运行时未提供连接信息")
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	closed := r.URL.Query().Get("closed") != "0"
	// host 是模糊筛选：面板上连接动辄上百条，只想看某个站时不必自己找。
	host := strings.TrimSpace(r.URL.Query().Get("host"))
	writeJSON(w, http.StatusOK, map[string]any{
		"connections": s.d.Connections(limit, closed, host),
	})
}

// handleBindings 返回当前的"注册域 → 节点"绑定。
func (s *Server) handleBindings(w http.ResponseWriter, r *http.Request) {
	if s.d.Bindings == nil {
		writeJSON(w, http.StatusOK, map[string]any{"bindings": []any{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bindings": s.d.Bindings()})
}

// handleUnbind 手动解绑：有些节点已经不通但绑定还没到期，得能立刻踢掉。
func (s *Server) handleUnbind(w http.ResponseWriter, r *http.Request) {
	if s.d.Unbind == nil {
		writeErr(w, http.StatusNotImplemented, "运行时未提供绑定管理")
		return
	}
	domain := r.PathValue("domain")
	if !s.d.Unbind(domain) {
		writeErr(w, http.StatusNotFound, "没有这个域名的绑定")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "domain": domain})
}

func (s *Server) handleCloseConn(w http.ResponseWriter, r *http.Request) {
	if s.d.CloseConn == nil {
		writeErr(w, http.StatusNotImplemented, "运行时未提供连接控制")
		return
	}
	id := r.PathValue("id")
	if !s.d.CloseConn(id) {
		writeErr(w, http.StatusNotFound, "连接不存在或已结束")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "closed": true})
}

func (s *Server) handleTraffic(w http.ResponseWriter, r *http.Request) {
	if s.d.Traffic == nil {
		writeErr(w, http.StatusNotImplemented, "运行时未提供流量采样")
		return
	}
	window := 60
	if v := r.URL.Query().Get("window"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			window = n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"points": s.d.Traffic(window)})
}

// handleProbeResults 返回某一目标最近若干次探测明细。
func (s *Server) handleProbeResults(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.URL.Query().Get("target"))
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	rows, err := s.d.Store.RecentProbeResults(r.Context(), target, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if rows == nil {
		rows = []store.ProbeRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"target": target, "results": rows})
}

// handleLogs 读取日志文件尾部，供 Web UI 的"日志"页轮询。
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	lines := 200
	if v := r.URL.Query().Get("lines"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 2000 {
			lines = n
		}
	}
	path := s.d.LogFile
	if path == "" && s.d.Cfg != nil {
		path = filepath.Join(s.d.Cfg.Log.Dir, "seno.log")
	}
	if path == "" {
		// 没有落盘日志时给空文本，而不是 500——日志页显示"暂无"更合理。
		writeJSON(w, http.StatusOK, map[string]any{"file": "", "text": ""})
		return
	}
	text, err := tailLines(path, lines, 512<<10)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"file": path, "text": text})
}

// tailLines 从文件尾部读取最多 maxBytes，再截取最后 n 行。
func tailLines(path string, n, maxBytes int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := st.Size()
	off := int64(0)
	if size > int64(maxBytes) {
		off = size - int64(maxBytes)
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return "", err
	}
	buf, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)))
	if err != nil {
		return "", err
	}
	text := string(buf)
	if off > 0 {
		// 丢掉被截断的首行
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
	}
	parts := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(parts) > n {
		parts = parts[len(parts)-n:]
	}
	return strings.Join(parts, "\n"), nil
}

// ---- 设置与规则文件 ----
//
// 配置只能通过结构化字段读写：Web UI 全部是表单，不提供 YAML 编辑框。
// yaml 字段仍然返回/接受，只是给 curl 与排障用的，前端不展示编辑器。

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	if s.d.Cfg == nil || s.d.ConfigPath == "" {
		writeErr(w, http.StatusNotImplemented, "配置路径未知")
		return
	}
	// 以磁盘上的文件为准：手改过文件（或上一次保存后没重启）时，
	// 表单里显示的应该是最新内容，而不是进程启动时的快照。
	cfg, err := config.Load(s.d.ConfigPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	raw, err := os.ReadFile(s.d.ConfigPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":   s.d.ConfigPath,
		"config": cfg,
		"yaml":   string(raw),
		// 改了就需要重启核心的字段：前端直接在对应表单项上打「需重启」标记，
		// 比一句"部分改动需要重启"的抽象提示有用得多。
		"restart_fields": s.d.RestartFields,
	})
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	if s.d.ConfigPath == "" {
		writeErr(w, http.StatusNotImplemented, "配置路径未知")
		return
	}
	var body struct {
		YAML   string         `json:"yaml"`
		Config *config.Config `json:"config"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	var text []byte
	switch {
	case body.Config != nil:
		raw, err := yaml.Marshal(body.Config)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		text = raw
	case strings.TrimSpace(body.YAML) != "":
		text = []byte(body.YAML)
	default:
		writeErr(w, http.StatusBadRequest, "缺少 config")
		return
	}
	// 用与启动时完全相同的解析器校验：未知字段、类型错误、非法值都当场拒绝，
	// 避免"保存成功、重启后带着默认值跑起来"这种最难排查的情况。
	cfg, err := config.Parse(text)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// 写回规范化的 YAML（默认值补齐、时长化简为 "10m"）。
	final, err := yaml.Marshal(cfg)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	backup := s.d.ConfigPath + ".bak"
	if raw, err := os.ReadFile(s.d.ConfigPath); err == nil {
		if err := writeFileAtomic(backup, raw, 0o600); err != nil {
			writeErr(w, http.StatusInternalServerError, "写备份失败: "+err.Error())
			return
		}
	}
	if err := writeFileAtomic(s.d.ConfigPath, final, 0o600); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// 保存成功后立刻应用能热更的部分：DNS、探测参数、runtime、日志级别、
	// token 都不需要重启；只有监听地址、TUN、fake-ip 段这类
	// "占了端口/建了设备"的改动必须重启才生效。
	restart := []string{}
	applied := []string{}
	if s.d.HotApply != nil {
		restart = s.d.HotApply(cfg)
		applied = hotApplied(cfg, restart)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"saved": true, "need_restart": len(restart) > 0, "restart_fields": restart,
		"applied_fields": applied, "backup": backup, "config": cfg,
	})
}

// hotApplied 粗略给出"这次已生效的字段"，只用于前端提示，不参与逻辑判断。
func hotApplied(cfg *config.Config, restart []string) []string {
	all := []string{
		"api_token", "log.level", "dns.servers", "dns.timeout", "dns.enable_ipv6",
		"probe.concurrency", "probe.timeout", "probe.default_interval",
		"probe.max_paths_per_target", "probe.max_bytes", "probe.stale_after",
		"runtime", "storage.retention_days", "fetch",
	}
	skip := map[string]bool{}
	for _, f := range restart {
		skip[f] = true
	}
	out := make([]string, 0, len(all))
	for _, f := range all {
		if !skip[f] {
			out = append(out, f)
		}
	}
	return out
}

func (s *Server) handleGetRules(w http.ResponseWriter, r *http.Request) {
	f, err := rule.LoadRules(s.d.RulesPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.serveData(w, s.d.RulesPath, f)
}

func (s *Server) handlePutRules(w http.ResponseWriter, r *http.Request) {
	s.putStructuredYAML(w, r, s.d.RulesPath, func() any { return &rule.RulesFile{} }, func(p string) error {
		rf, err := rule.LoadRules(p)
		if err != nil {
			return err
		}
		tf, err := rule.LoadTargets(s.d.TargetsPath)
		if err != nil {
			return fmt.Errorf("读取现有目标失败: %w", err)
		}
		if err := rule.ValidateRulesFile(rf, tf); err != nil {
			return err
		}
		// 校验通过后按归位顺序写回临时文件：落盘顺序即页面顺序。
		return rule.SaveRules(p, rf)
	})
}

func (s *Server) handleGetTargets(w http.ResponseWriter, r *http.Request) {
	f, err := rule.LoadTargets(s.d.TargetsPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.serveData(w, s.d.TargetsPath, f)
}

func (s *Server) handlePutTargets(w http.ResponseWriter, r *http.Request) {
	s.putStructuredYAML(w, r, s.d.TargetsPath, func() any { return &rule.TargetsFile{} }, func(p string) error {
		tf, err := rule.LoadTargets(p)
		if err != nil {
			return err
		}
		if err := rule.ValidateTargetsFile(tf); err != nil {
			return err
		}
		// 目标改名或删除后，现有规则里的 action 可能指向不存在的 target；
		// 这种情况必须在保存时拦住，否则下次启动直接起不来。
		rf, err := rule.LoadRules(s.d.RulesPath)
		if err != nil {
			return fmt.Errorf("读取现有规则失败: %w", err)
		}
		if err := rule.ValidateRulesFile(rf, tf); err != nil {
			return fmt.Errorf("与现有规则冲突: %w", err)
		}
		return nil
	})
}

func (s *Server) handleGetRuleSets(w http.ResponseWriter, r *http.Request) {
	f, err := rule.LoadRuleSets(s.d.RuleSetsPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.serveData(w, s.d.RuleSetsPath, f)
}

func (s *Server) handlePutRuleSets(w http.ResponseWriter, r *http.Request) {
	s.putStructuredYAML(w, r, s.d.RuleSetsPath, func() any { return &rule.RuleSets{} }, func(p string) error {
		_, err := rule.LoadRuleSets(p)
		return err
	})
}

// serveData 同时返回结构化数据与原文，前端只使用 data。
func (s *Server) serveData(w http.ResponseWriter, path string, data any) {
	raw, err := os.ReadFile(path)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path": path,
		"data": data,
		"yaml": string(raw),
	})
}

// putStructuredYAML 处理结构化写入：
//   - body.data 非空：反序列化到 newTarget() 返回的空结构，再转成 YAML 落临时文件；
//   - body.yaml 非空：直接把原文落临时文件（curl 与排障用）。
//
// 两条路径都要过同一个 Loader，通过后才 rename 覆盖正式文件。
func (s *Server) putStructuredYAML(w http.ResponseWriter, r *http.Request, path string, newTarget func() any, validate func(string) error) {
	if path == "" {
		writeErr(w, http.StatusNotImplemented, "文件路径未知")
		return
	}
	var body struct {
		YAML string          `json:"yaml"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	var text []byte
	switch {
	case len(body.Data) > 0 && string(body.Data) != "null":
		target := newTarget()
		if err := json.Unmarshal(body.Data, target); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid data: "+err.Error())
			return
		}
		raw, err := yaml.Marshal(target)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		text = raw
	case strings.TrimSpace(body.YAML) != "":
		text = []byte(body.YAML)
	default:
		writeErr(w, http.StatusBadRequest, "缺少 data")
		return
	}

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, text, 0o644); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := validate(tmp); err != nil {
		_ = os.Remove(tmp)
		// 校验错误里会带临时路径，替换回真实文件名，提示才对得上用户看到的东西。
		msg := strings.ReplaceAll(err.Error(), tmp, path)
		writeErr(w, http.StatusBadRequest, "校验失败: "+msg)
		return
	}
	// 留一份上一次的版本：规则写坏了可以手工拿回来。
	backup := path + ".bak"
	if raw, err := os.ReadFile(path); err == nil {
		if err := os.WriteFile(backup, raw, 0o644); err != nil {
			_ = os.Remove(tmp)
			writeErr(w, http.StatusInternalServerError, "写备份失败: "+err.Error())
			return
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// 规则、目标、规则集都以"换快照"的方式热加载：写完当场生效。
	// 失败时文件已落盘，但内存还是旧规则，所以提示需要重启。
	applied, applyErr := false, ""
	if s.d.ReloadRules != nil {
		if err := s.d.ReloadRules(); err != nil {
			applyErr = err.Error()
		} else {
			applied = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"saved": true, "applied": applied, "need_restart": !applied,
		"apply_error": applyErr, "backup": backup,
	})
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".seno-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

// ---- 导入 ----

// handleImport 接收 URL 或文本，解析成节点后写入节点池（与 CLI import 同一套逻辑）。
func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	if s.d.Pool == nil {
		writeErr(w, http.StatusNotImplemented, "节点池未初始化")
		return
	}
	var body struct {
		URL  string `json:"url"`
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	var data []byte
	switch {
	case strings.TrimSpace(body.Text) != "":
		data = []byte(body.Text)
	case strings.TrimSpace(body.URL) != "":
		client := &http.Client{Timeout: 60 * time.Second}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, fetchx.Rewrite(strings.TrimSpace(body.URL)), nil)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		req.Header.Set("User-Agent", version.UA())
		resp, err := client.Do(req)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			writeErr(w, http.StatusBadGateway, "HTTP "+resp.Status)
			return
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, "url 与 text 至少要有一个")
		return
	}

	nodes, skipped, dropped, cerr := collector.ParseClash(data, "web")
	var res *collector.Result
	if cerr != nil || len(nodes) == 0 {
		res = collector.ParseRawText(data, "web")
	} else {
		res = &collector.Result{Nodes: nodes, Skipped: skipped, DroppedKeys: dropped, Files: 1}
	}
	if len(res.Nodes) == 0 {
		writeErr(w, http.StatusBadRequest, "没有解析出可用节点: "+strings.Join(res.Errors, "; "))
		return
	}
	sum, err := s.d.Pool.Apply(r.Context(), res.Nodes, "web", "keep", res.Skipped)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"added":   sum.Added,
		"updated": sum.Updated,
		"skipped": sum.Skipped,
		"reason":  sum.ByReason,
	})
}

// handleConfigCheck 与启动前的体检走同一套逻辑（internal/checks），
// 页面上看到的报告和 `seno config check` 完全一致。
func (s *Server) handleConfigCheck(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.d.ConfigPath) == "" {
		writeErr(w, http.StatusNotImplemented, "配置路径未知")
		return
	}
	writeJSON(w, http.StatusOK, checks.Run(s.d.ConfigPath))
}

// handleDoctor 跑环境自检。SkipPorts 必须在服务内部打开：这一路请求就来自
// 正在监听的那个端口，报"端口被占用"只会制造假问题。
func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.d.ConfigPath) == "" {
		writeErr(w, http.StatusNotImplemented, "配置路径未知")
		return
	}
	rep, err := doctor.Run(s.d.ConfigPath, doctor.Options{SkipPorts: true})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

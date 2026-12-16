package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/FanchangWang/seno/internal/checks"
	"github.com/FanchangWang/seno/internal/version"
	"gopkg.in/yaml.v3"
)

// 配置导入导出的思路：导出是一份 JSON，里面装 5 份 YAML 的原文本；导入先拿
// "现有文件 + 包里要覆盖的几份"在临时目录拼出一份完整配置跑体检，通过了才落盘。
// 这样坏的配置包进不来，而且不需要为每份文件各写一套校验。

type configBundle struct {
	Format   string            `json:"format"`
	Version  int               `json:"version"`
	Exported string            `json:"exported_at"`
	Source   map[string]string `json:"source"`
	Files    map[string]string `json:"files"`
	Secrets  bool              `json:"secrets_included"`
}

const bundleFormat = "seno-config"

// handleConfigExport 打包当前配置。files 用逗号分隔相对路径（默认全导），
// secrets=1 才保留 api_token —— 用户明确要求导出时能逐项选择要不要敏感信息。
func (s *Server) handleConfigExport(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.d.ConfigPath) == "" {
		writeErr(w, http.StatusNotImplemented, "配置路径未知")
		return
	}
	root := filepath.Dir(s.d.ConfigPath)
	only := parseFileList(r.URL.Query().Get("files"))
	secrets := r.URL.Query().Get("secrets") == "1"

	b := configBundle{
		Format:   bundleFormat,
		Version:  1,
		Exported: time.Now().Format(time.RFC3339),
		Source:   map[string]string{"version": version.Version},
		Files:    map[string]string{},
		Secrets:  secrets,
	}
	if host, err := os.Hostname(); err == nil {
		b.Source["host"] = host
	}

	for _, rel := range checks.ConfigFiles() {
		if only != nil && !only[rel] {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			// 文件不存在（例如还没配订阅源）就不放进包里，导入时也不会动它。
			continue
		}
		text := string(raw)
		if rel == "config.yaml" && !secrets {
			text = stripAPIToken(text)
		}
		b.Files[rel] = text
	}
	if len(b.Files) == 0 {
		writeErr(w, http.StatusBadRequest, "没有可导出的文件")
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="seno-config-%s.json"`, time.Now().Format("20060102-150405")))
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(b)
}

// handleConfigImport 把包里的若干份文件覆盖到配置目录。
//
// apply 是用户勾选要覆盖的文件；没勾的一律不碰。校验用的是拼出来的完整配置，
// 所以"只导入 rules 但和新 targets 不匹配"这种情况也能在落盘前拦住。
//
// override_listen=false（默认）时，config.yaml 里的 listen.mixed / listen.api
// 会换成本机当前的值：从别人的机器导进来的包，端口几乎必然与本机不同
// （7890 被占、面板 9090 已被别的实例监听），照搬过去导入完就连不上了。
// 想整体搬过去的话，前端会先把差异摆出来让用户勾选。
func (s *Server) handleConfigImport(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.d.ConfigPath) == "" {
		writeErr(w, http.StatusNotImplemented, "配置路径未知")
		return
	}
	var in struct {
		Files         map[string]string `json:"files"`
		Apply         []string          `json:"apply"`
		OverrideMixed bool              `json:"override_mixed"`
		OverrideAPI   bool              `json:"override_api"`
		// OverrideToken：包里的 API Token 是否也覆盖本机。默认不覆盖——
		// 覆盖了这个浏览器手里那份 Token 就作废了，导入完页面立刻全是 401。
		// 真勾了就把新 Token 回给前端，前端自己换上，不用用户手抄。
		OverrideToken bool `json:"override_token"`
		// OverrideListen 是老字段：老前端只给一个勾选框时同时覆盖两处。新前端不用它。
		OverrideListen bool `json:"override_listen"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON："+err.Error())
		return
	}

	allowed := map[string]bool{}
	for _, rel := range checks.ConfigFiles() {
		allowed[rel] = true
	}
	apply := make([]string, 0, len(in.Apply))
	seen := map[string]bool{}
	for _, rel := range in.Apply {
		if !allowed[rel] {
			writeErr(w, http.StatusBadRequest, "不认识的文件："+rel)
			return
		}
		if _, ok := in.Files[rel]; !ok {
			writeErr(w, http.StatusBadRequest, "勾了 "+rel+" 但包里没有这份文件")
			return
		}
		if seen[rel] {
			continue
		}
		seen[rel] = true
		apply = append(apply, rel)
	}
	if len(apply) == 0 {
		writeErr(w, http.StatusBadRequest, "没有选择任何要覆盖的配置块")
		return
	}

	root := filepath.Dir(s.d.ConfigPath)
	// 本地监听地址先读出来：后面既用它决定要不要覆盖，也用它保住本机端口。
	localMixed, localAPI := s.currentListen()
	incomingMixed, incomingAPI := listenOf(in.Files["config.yaml"])
	localToken := s.diskToken()
	incomingToken := tokenOf(in.Files["config.yaml"])
	// 代理与面板分开勾：只想换面板端口、保留本地代理口的场景很常见。
	keepMixed, keepAPI := in.OverrideMixed, in.OverrideAPI
	if in.OverrideListen {
		keepMixed, keepAPI = true, true
	}
	// Token 也是一项：包里的 Token 和本机不同才谈得上覆盖。
	// 包里没有 Token（导出时没勾"含 Token"）时，"覆盖"等于把鉴权关掉，
	// 一律按保留本机处理——想清空 Token 去系统设置里做。
	tokenChanged := seen["config.yaml"] && incomingToken != "" && incomingToken != localToken
	keepToken := in.OverrideToken && incomingToken != ""
	if seen["config.yaml"] && !(keepMixed && keepAPI) {
		// 没勾的那一项传本机值，勾了的那项传空串让 overrideListen 跳过。
		patched, perr := overrideListen(in.Files["config.yaml"],
			pickIf(!keepMixed, localMixed, ""), pickIf(!keepAPI, localAPI, ""))
		if perr != nil {
			writeErr(w, http.StatusBadRequest, "改写监听地址失败："+perr.Error())
			return
		}
		in.Files["config.yaml"] = patched
	}
	if seen["config.yaml"] && !keepToken && localToken != incomingToken {
		// 不覆盖 Token：把本机那份写回去。否则导入完这个浏览器的 Token 就失效了。
		patched, perr := overrideToken(in.Files["config.yaml"], localToken)
		if perr != nil {
			writeErr(w, http.StatusBadRequest, "改写 API Token 失败："+perr.Error())
			return
		}
		in.Files["config.yaml"] = patched
	}

	tmp, err := os.MkdirTemp("", "seno-import-*")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.RemoveAll(tmp)

	// 拼一份"导入后"的完整配置：现有文件为底，勾选的用包里的内容盖掉。
	for _, rel := range checks.ConfigFiles() {
		var content []byte
		if seen[rel] {
			content = []byte(in.Files[rel])
		} else {
			existing, rerr := os.ReadFile(filepath.Join(root, rel))
			if rerr != nil {
				continue // 本来就没有的文件，导入后也还是没有
			}
			content = existing
		}
		p := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err := os.WriteFile(p, content, 0o644); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	rep := checks.Run(filepath.Join(tmp, "config.yaml"))
	if !rep.OK {
		writeErr(w, http.StatusBadRequest, "这份包导入后会得到坏配置，已拒绝：\n"+rep.ErrLines())
		return
	}

	// 校验通过才落盘；每份先留 .bak，和其它保存路径的习惯保持一致。
	written := make([]string, 0, len(apply))
	for _, rel := range apply {
		p := filepath.Join(root, rel)
		if old, rerr := os.ReadFile(p); rerr == nil {
			_ = os.WriteFile(p+".bak", old, 0o644)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err := os.WriteFile(p, []byte(in.Files[rel]), 0o644); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		written = append(written, rel)
	}

	needRestart := seen["config.yaml"]
	msg := "已导入：" + strings.Join(written, "、")
	if needRestart {
		msg += "。主配置的改动需要重启核心才生效"
		var kept []string
		if !keepMixed && incomingMixed != localMixed {
			kept = append(kept, "代理 "+listenText(localMixed))
		}
		if !keepAPI && incomingAPI != localAPI {
			kept = append(kept, "面板 "+listenText(localAPI))
		}
		if len(kept) > 0 {
			msg += "（" + strings.Join(kept, "，") + " 保留本机）"
		}
		if !keepToken && tokenChanged {
			msg += "（API Token 保留本机，当前浏览器不用重新登录）"
		}
		if keepToken && tokenChanged {
			msg += "（API Token 已换成包里的，重启后本浏览器自动改用新 Token）"
		}
	}
	out := map[string]any{
		"written":      written,
		"need_restart": needRestart,
		"message":      msg,
	}
	if keepToken && tokenChanged {
		// 只在这种时候回 Token：用户明确选了覆盖，不回前端就必然 401。
		out["api_token"] = incomingToken
		out["token_changed"] = true
	}
	writeJSON(w, http.StatusOK, out)
}

// handleConfigImportPreview 只回答一件事：这个包里的监听地址和本机是否不同。
// 前端拿它决定要不要把"覆盖本地监听"的勾选项摆出来，不写盘、不改任何东西。
func (s *Server) handleConfigImportPreview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Files map[string]string `json:"files"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON："+err.Error())
		return
	}
	text, ok := in.Files["config.yaml"]
	localMixed, localAPI := s.currentListen()
	localToken := s.diskToken()
	out := map[string]any{
		"local": map[string]string{
			"mixed": localMixed, "api": localAPI, "token": maskToken(localToken),
		},
	}
	if !ok {
		out["has_config"] = false
		writeJSON(w, http.StatusOK, out)
		return
	}
	inMixed, inAPI := listenOf(text)
	inToken := tokenOf(text)
	out["has_config"] = true
	out["incoming"] = map[string]string{
		"mixed": inMixed, "api": inAPI, "token": maskToken(inToken),
	}
	// 包里没带 Token（导出时没勾"含 Token"）：导入不会动本机 Token，
	// 前端据此把这一行显示成"只能保留本机"，别让人以为勾一下就会清空鉴权。
	out["incoming_has_token"] = inToken != ""
	changed := []string{}
	if inMixed != localMixed {
		changed = append(changed, "mixed")
	}
	if inAPI != localAPI {
		changed = append(changed, "api")
	}
	if inToken != "" && inToken != localToken {
		changed = append(changed, "token")
	}
	out["diff"] = map[string]bool{
		"mixed": inMixed != localMixed,
		"api":   inAPI != localAPI,
		"token": inToken != "" && inToken != localToken,
	}
	out["any_diff"] = len(changed) > 0
	out["changed"] = changed
	writeJSON(w, http.StatusOK, out)
}

// maskToken 只露出头尾各 4 位，够用户认出"这是不是同一个 Token"，但泄漏不了。
func maskToken(t string) string {
	if strings.TrimSpace(t) == "" {
		return ""
	}
	r := []rune(t)
	if len(r) <= 8 {
		return "已设置"
	}
	return string(r[:4]) + "…" + string(r[len(r)-4:])
}

// diskToken 读本机配置文件里的 api_token（读不到就返回空串）。
// 与 currentListen 同一套口径：看的是这份磁盘上的配置，而不是运行中内存里的值。
func (s *Server) diskToken() string {
	if strings.TrimSpace(s.d.ConfigPath) == "" {
		return ""
	}
	raw, err := os.ReadFile(s.d.ConfigPath)
	if err != nil {
		return ""
	}
	return tokenOf(string(raw))
}

// tokenOf 从 config.yaml 文本里取出 listen.api_token。
func tokenOf(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	var doc struct {
		Listen struct {
			APIToken string `yaml:"api_token"`
		} `yaml:"listen"`
	}
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return ""
	}
	return doc.Listen.APIToken
}

// overrideToken 把 config.yaml 文本里的 listen.api_token 换成本机的值。
// 用 yaml.Node 逐层找，注释与其余字段原样保留；空串表示"本机本来就没设 Token"，
// 这种情况也要真的写回空，否则包里那个 Token 会被留下来。
func overrideToken(text, token string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return text, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return "", err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return text, nil
	}
	setListenToken(doc.Content[0], token)
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// setListenToken 写 listen.api_token（没有这个映射就补一个）。
func setListenToken(m *yaml.Node, token string) {
	var listen *yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == "listen" {
			listen = m.Content[i+1]
			break
		}
	}
	if listen == nil || listen.Kind != yaml.MappingNode {
		listen = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		m.Content = append(m.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "listen"}, listen)
	}
	for i := 0; i+1 < len(listen.Content); i += 2 {
		if listen.Content[i].Value != "api_token" {
			continue
		}
		n := listen.Content[i+1]
		n.Kind = yaml.ScalarNode
		n.Tag = "!!str"
		n.Value = token
		n.Style = 0
		return
	}
	listen.Content = append(listen.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "api_token"},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: token})
}

// pickIf 是个小三元：cond 为真取 a，否则取 b。给"没勾覆盖就保留本机"那段用。
func pickIf(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

// currentListen 读本机配置文件里的监听地址（读不到就返回空串）。
func (s *Server) currentListen() (mixed, api string) {
	if strings.TrimSpace(s.d.ConfigPath) == "" {
		return "", ""
	}
	raw, err := os.ReadFile(s.d.ConfigPath)
	if err != nil {
		return "", ""
	}
	return listenOf(string(raw))
}

// listenOf 从 config.yaml 文本里取出 listen.mixed / listen.api。
func listenOf(text string) (mixed, api string) {
	if strings.TrimSpace(text) == "" {
		return "", ""
	}
	var doc struct {
		Listen struct {
			Mixed string `yaml:"mixed"`
			API   string `yaml:"api"`
		} `yaml:"listen"`
	}
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return "", ""
	}
	return doc.Listen.Mixed, doc.Listen.API
}

// overrideListen 把 config.yaml 文本里的 listen.mixed / listen.api 换成本机的值。
// 用 yaml.Node 而不是 map：注释、字段顺序、其余内容原样保留，
// 导入进来的配置和导出时长得一样，只有这两个值被替换。
func overrideListen(text, mixed, api string) (string, error) {
	if strings.TrimSpace(text) == "" || (mixed == "" && api == "") {
		return text, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return "", err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return text, nil
	}
	setInMap(doc.Content[0], "listen", map[string]string{"mixed": mixed, "api": api})
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// setInMap 在 mapping 节点里找到 key（没有就追加），再把它下面的子键写成给定值。
func setInMap(m *yaml.Node, key string, kv map[string]string) {
	var target *yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			target = m.Content[i+1]
			break
		}
	}
	if target == nil || target.Kind != yaml.MappingNode {
		target = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if len(m.Content) == 0 {
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, target)
		} else {
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, target)
		}
	}
	for k, v := range kv {
		if v == "" {
			continue
		}
		var node *yaml.Node
		for i := 0; i+1 < len(target.Content); i += 2 {
			if target.Content[i].Value == k {
				node = target.Content[i+1]
				break
			}
		}
		if node == nil {
			target.Content = append(target.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v})
			continue
		}
		node.Kind = yaml.ScalarNode
		node.Tag = "!!str"
		node.Value = v
		node.Style = 0
	}
}

// listenText 空地址给个占位，免得提示里出现"保留本机："两个空格。
func listenText(addr string) string {
	if strings.TrimSpace(addr) == "" {
		return "（默认）"
	}
	return addr
}

// parseFileList 把 "config,targets" 这样的简写展开成相对路径集合。
// 空字符串返回 nil 表示"全都要"。
func parseFileList(q string) map[string]bool {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil
	}
	alias := map[string]string{
		"config":   "config.yaml",
		"targets":  "rules/targets.yaml",
		"rules":    "rules/rules.yaml",
		"rulesets": "rules/rulesets.yaml",
		"sources":  "sources/sources.yaml",
	}
	out := map[string]bool{}
	for _, part := range strings.Split(q, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if rel, ok := alias[part]; ok {
			out[rel] = true
			continue
		}
		out[part] = true
	}
	return out
}

// stripAPIToken 把 config.yaml 里的 api_token 清空，其余内容原样保留。
// 走 YAML 解析而不是正则替换：token 可能带引号、可能写成 "" 或 ”，
// 正则改不干净。
func stripAPIToken(text string) string {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return text // 解析不了就原样导出，用户自己决定
	}
	if listen, ok := doc["listen"].(map[string]any); ok {
		listen["api_token"] = ""
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return text
	}
	return string(out)
}

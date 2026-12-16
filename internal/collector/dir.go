package collector

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
)

// Result 是一次采集的原始产出，尚未去重、尚未落盘。
type Result struct {
	Nodes       []model.Node
	Skipped     map[SkipReason]int
	DroppedKeys []string
	Files       int
	Errors      []string
}

func newResult() *Result {
	return &Result{Skipped: map[SkipReason]int{}}
}

func (r *Result) skip(reason SkipReason) {
	r.Skipped[reason]++
}

func (r *Result) errf(msg string) {
	if len(r.Errors) < 20 { // 只留前 20 条，避免一份坏配置刷屏
		r.Errors = append(r.Errors, msg)
	}
}

// DefaultDialects 是不指定 dialects 时用的白名单：把这里支持的方言目录全采。
//
// 为什么不让它"空就是空"：面板上新建一条 archive 订阅时没有 dialects 这一栏，
// 空白名单会让 WalkDir 一个目录都不进，表现为"拉取成功但解析出 0 个节点"，
// 用户只会以为是订阅坏了。
var DefaultDialects = []string{
	"clash", "clash.meta", "clash.meta2", "metawj", "quick",
	"xray", "v2rayN", "singbox",
	"hysteria", "hysteria2", "trojan", "trojan-go", "mieru",
	"SS", "SS-Kcptun", "SS-v2ray", "SS-Plugin", "ssr", "ssr-wj",
}

// WalkDir 按 4.2 方言白名单遍历解包目录。
// 只解析下表目录/文件，其余一律跳过——ipupdate 里有二十多个不支持的协议目录。
func WalkDir(root string, dialects []string, source string) *Result {
	res := newResult()
	if len(dialects) == 0 {
		dialects = DefaultDialects
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		res.errf("读取目录失败: " + err.Error())
		return res
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !contains(dialects, name) {
			continue
		}
		dir := filepath.Join(root, name)
		res.Files++
		parseDialectDir(dir, name, source, res)
	}
	return res
}

func parseDialectDir(dir, dialect, source string, res *Result) {
	// ipupdate 的 ipp/ 把每个节点放在编号子目录里（hysteria2/1/config.json、
	// clash.meta2/3/config.yaml）。目录本身没有配置文件时下钻一层再解析。
	if subs := childConfigDirs(dir); len(subs) > 0 {
		for _, d := range subs {
			parseDialectDir(d, dialect, source, res)
		}
		return
	}
	// 目录别名：ipupdate 里把带插件的 SS 与 trojan-go 放在独立目录，格式与主目录一致。
	switch dialect {
	case "SS-Kcptun", "SS-v2ray", "SS-Plugin":
		dialect = "SS"
	case "trojan-go":
		dialect = "trojan"
	case "ssr-wj":
		dialect = "ssr"
	}
	switch dialect {
	case "clash", "clash.meta", "clash.meta2", "metawj", "quick":
		data, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
		if err != nil {
			// 有些目录文件名是大写或多层，兜底找一个 yaml。
			data, err = readFirstWithExt(dir, ".yaml", ".yml")
		}
		if err != nil {
			res.skip(SkipEmpty)
			return
		}
		nodes, skipped, dropped, err := ParseClash(data, source)
		if err != nil {
			res.errf(dialect + ": " + err.Error())
			res.skip(SkipParse)
			return
		}
		res.Nodes = append(res.Nodes, nodes...)
		res.DroppedKeys = append(res.DroppedKeys, dropped...)
		mergeSkip(res.Skipped, skipped)
	case "xray", "v2rayN", "singbox":
		data, err := os.ReadFile(filepath.Join(dir, "config.json"))
		if err != nil {
			data, err = readFirstWithExt(dir, ".json")
		}
		if err != nil {
			res.skip(SkipEmpty)
			return
		}
		nodes, reason, err := ParseJSONDialect(dialect, data, source)
		if err != nil {
			res.errf(dialect + ": " + err.Error())
			res.skip(reason)
			return
		}
		res.Nodes = append(res.Nodes, nodes...)
	case "hysteria", "hysteria2", "trojan", "mieru":
		files, err := filesWithExt(dir, ".json")
		if err != nil || len(files) == 0 {
			res.skip(SkipEmpty)
			return
		}
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				res.errf(f + ": " + err.Error())
				continue
			}
			nodes, reason, err := ParseJSONDialect(dialect, data, source)
			if err != nil {
				res.errf(filepath.Base(f) + ": " + err.Error())
				res.skip(reason)
				continue
			}
			res.Nodes = append(res.Nodes, nodes...)
		}
	case "SS", "ssr", "ssr-wj":
		files, err := filesWithExt(dir, ".txt", ".json", "")
		if err != nil || len(files) == 0 {
			res.skip(SkipEmpty)
			return
		}
		for _, f := range files {
			raw, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			data, derr := decodeFileBase64(raw)
			if derr != nil {
				// 有些源直接给明文 JSON，也接受。
				data = raw
			}
			d := dialect
			nodes, reason, err := ParseJSONDialect(d, data, source)
			if err != nil {
				res.errf(filepath.Base(f) + ": " + err.Error())
				res.skip(reason)
				continue
			}
			res.Nodes = append(res.Nodes, nodes...)
		}
	}
}

// ParseRawText 处理 raw 来源：逐行 URI。
func ParseRawText(data []byte, source string) *Result {
	res := newResult()
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		n, reason, err := ParseURI(line, source)
		if err != nil {
			res.skip(reason)
			if reason == SkipParse && len(res.Errors) < 5 {
				res.errf("URI 解析失败: " + err.Error())
			}
			continue
		}
		res.Nodes = append(res.Nodes, *n)
	}
	return res
}

func mergeSkip(dst map[SkipReason]int, src map[SkipReason]int) {
	for k, v := range src {
		dst[k] += v
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func filesWithExt(dir string, exts ...string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		// 跳过 .gitkeep 之类占位文件与空文件，否则会被计入失败并刷告警。
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if info, err := e.Info(); err == nil && info.Size() == 0 {
			continue
		}
		name := strings.ToLower(e.Name())
		if len(exts) == 0 {
			out = append(out, filepath.Join(dir, e.Name()))
			continue
		}
		for _, ext := range exts {
			if ext == "" || strings.HasSuffix(name, ext) {
				out = append(out, filepath.Join(dir, e.Name()))
				break
			}
		}
	}
	return out, nil
}

// childConfigDirs 在目录本身没有配置文件的返回它的子目录，
// 用于 ipupdate ipp/ 这种"每个节点一个编号子目录"的布局。
func childConfigDirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var subs []string
	files := 0
	for _, e := range entries {
		if e.IsDir() {
			subs = append(subs, filepath.Join(dir, e.Name()))
			continue
		}
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if info, err := e.Info(); err == nil && info.Size() == 0 {
			continue
		}
		files++
	}
	if files > 0 || len(subs) == 0 {
		return nil
	}
	return subs
}

func readFirstWithExt(dir string, exts ...string) ([]byte, error) {
	files, err := filesWithExt(dir, exts...)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, os.ErrNotExist
	}
	return os.ReadFile(files[0])
}

func decodeFileBase64(raw []byte) ([]byte, error) {
	return b64Decode(strings.TrimSpace(string(raw)))
}

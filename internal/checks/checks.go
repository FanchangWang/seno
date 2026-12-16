// Package checks 做"不启动进程也能跑"的配置体检。
//
// 五份配置各自有加载与校验逻辑（config.Load、rule.LoadTargets、
// rule.LoadRules、rule.LoadRuleSets、source.Load），但这些函数都是"遇到
// 第一个错就返回"，一次只能看到一条。这个包把它们串起来，让调用方一次拿到
// 整份报告：哪几个文件坏了、坏在哪、还有哪些只是提醒。
//
// 用途有两处：
//   - `seno config check`：离线跑，退出码非 0 表示有错误；
//   - serve 启动前：不通过就先尝试用 .bak 回滚一次，仍不通过就不启动。
package checks

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/rule"
	"github.com/FanchangWang/seno/internal/source"
)

// 问题级别。
const (
	LevelError = "error"
	LevelWarn  = "warn"
)

// geoWarnAge 是 geo 数据的"该更新了"阈值。数据源每周更新，超过一个月没动
// 基本说明自动更新没跑起来，但这不是致命错误。
const geoWarnAge = 30 * 24 * time.Hour

// Issue 是一条具体问题。
type Issue struct {
	File   string `json:"file"`
	Level  string `json:"level"`
	Detail string `json:"detail"`
}

// Item 是"这份文件检查过了，结果如何"，用于给用户看清单全貌，
// 而不是只看到出错的那几份。
type Item struct {
	File   string `json:"file"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Report 是一次体检的完整结果。
type Report struct {
	Root     string  `json:"root"`
	OK       bool    `json:"ok"`
	Errors   int     `json:"errors"`
	Warnings int     `json:"warnings"`
	Items    []Item  `json:"items"`
	Issues   []Issue `json:"issues"`
}

// ConfigFiles 返回参与体检的文件（相对配置根），回滚逻辑也用这份清单。
func ConfigFiles() []string {
	return []string{
		"config.yaml",
		"rules/targets.yaml",
		"rules/rules.yaml",
		"rules/rulesets.yaml",
		"sources/sources.yaml",
	}
}

func (r *Report) add(file, level, detail string) {
	r.Issues = append(r.Issues, Issue{File: file, Level: level, Detail: detail})
	if level == LevelError {
		r.Errors++
	} else {
		r.Warnings++
	}
}

func (r *Report) item(file string, ok bool, detail string) {
	r.Items = append(r.Items, Item{File: file, OK: ok, Detail: detail})
}

// ErrLines 把错误整理成能直接打给用户看的多行文本（启动失败时用）。
func (r Report) ErrLines() string {
	var b strings.Builder
	fmt.Fprintf(&b, "配置检查未通过（%d 项错误）：\n", r.Errors)
	for _, is := range r.Issues {
		if is.Level != LevelError {
			continue
		}
		fmt.Fprintf(&b, "  - %s：%s\n", is.File, is.Detail)
	}
	b.WriteString("可执行 `seno config check` 看完整报告；配置目录里保留了上一版 .bak，修不好可以直接拷回来。")
	return b.String()
}

// Run 体检配置目录。configPath 指向 config/config.yaml，其余文件按
// 同目录的约定推导（与 config.Path 一致）。
//
// 主配置解析失败时仍继续检查其余文件：手改坏一个键名不该让我们看不到
// 另外三份文件的状态。
func Run(configPath string) Report {
	abs, err := filepath.Abs(configPath)
	if err != nil {
		abs = configPath
	}
	root := filepath.Dir(abs)
	rep := Report{Root: root}

	cfgName := "config.yaml"
	cfg, cerr := config.Load(abs)
	if cerr != nil {
		rep.add(cfgName, LevelError, cerr.Error())
		rep.item(cfgName, false, "解析失败")
	} else {
		rep.item(cfgName, true, "")
	}

	// 目标：先语法后语义。名字重复、域名归属重叠都在 ValidateTargetsFile 里。
	targetsName := "rules/targets.yaml"
	targetsPath := filepath.Join(root, "rules", "targets.yaml")
	tf, terr := rule.LoadTargets(targetsPath)
	if terr == nil {
		terr = rule.ValidateTargetsFile(tf)
	}
	if terr != nil {
		rep.add(targetsName, LevelError, terr.Error())
		rep.item(targetsName, false, "校验失败")
		tf = nil
	} else {
		rep.item(targetsName, true, "")
	}

	// 规则：action 必须能落到某个 target 上。目标本身坏了的话，
	// 这里只做语法加载——否则同一个根因会被报两次，看着像两个问题。
	rulesName := "rules/rules.yaml"
	rulesPath := filepath.Join(root, "rules", "rules.yaml")
	rf, rerr := rule.LoadRules(rulesPath)
	if rerr == nil && tf != nil {
		rerr = rule.ValidateRulesFile(rf, tf)
	}
	if rerr != nil {
		rep.add(rulesName, LevelError, rerr.Error())
		rep.item(rulesName, false, "校验失败")
	} else {
		rep.item(rulesName, true, "")
	}

	// 数据源：文件缺失不算错（LoadRuleSets 会给内置默认地址），但地址写错
	// 会让 geo 数据永远下不下来，必须拦住。
	setsName := "rules/rulesets.yaml"
	setsPath := filepath.Join(root, "rules", "rulesets.yaml")
	if _, err := os.Stat(setsPath); err != nil {
		rep.add(setsName, LevelWarn, "文件缺失，将使用内置默认下载地址")
	} else if rs, err := rule.LoadRuleSets(setsPath); err != nil {
		rep.add(setsName, LevelError, err.Error())
		rep.item(setsName, false, "校验失败")
	} else {
		bad := false
		for _, f := range []struct{ field, raw string }{
			{"geosite_url", rs.GeositeURL},
			{"geoip_url", rs.GeoIPURL},
		} {
			if strings.TrimSpace(f.raw) == "" {
				rep.add(setsName, LevelWarn, f.field+" 为空，将使用内置默认地址")
				continue
			}
			u, err := url.Parse(f.raw)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				rep.add(setsName, LevelError, f.field+" 不是合法的 http/https 地址："+f.raw)
				bad = true
			}
		}
		if bad {
			rep.item(setsName, false, "地址非法")
		} else {
			rep.item(setsName, true, "")
		}
	}

	// 来源：id 唯一、type、url/path、on_missing 都在 source.Load 里。
	srcName := "sources/sources.yaml"
	srcPath := filepath.Join(root, "sources", "sources.yaml")
	if _, err := os.Stat(srcPath); err != nil {
		rep.add(srcName, LevelWarn, "文件缺失，只能手工导入节点（seno import）")
	} else if _, err := source.Load(srcPath); err != nil {
		rep.add(srcName, LevelError, err.Error())
		rep.item(srcName, false, "校验失败")
	} else {
		rep.item(srcName, true, "")
	}

	// geo 数据：缺失时启动会自动下载，属于提醒；太久没更新说明自动更新没跑起来。
	if cfg != nil {
		dataDir := cfg.Data("data")
		if missing := rule.MissingGeoData(dataDir); len(missing) > 0 {
			rep.add("data/", LevelWarn, "缺少 "+strings.Join(missing, "、")+"，引用它的 geo 规则不会命中（启动时会自动下载）")
		} else {
			for _, name := range []string{"geosite.dat", "geoip.dat"} {
				st, err := os.Stat(filepath.Join(dataDir, name))
				if err != nil {
					continue
				}
				if age := time.Since(st.ModTime()); age > geoWarnAge {
					rep.add("data/"+name, LevelWarn, fmt.Sprintf("已经 %d 天没更新，分类可能过时", int(age.Hours()/24)))
				}
			}
		}
	}

	rep.OK = rep.Errors == 0
	return rep
}

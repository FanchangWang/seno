package rule

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/FanchangWang/seno/internal/config"
	"gopkg.in/yaml.v3"
)

// 保留 action 只剩两个：直连与"随便挑一个可用路径"。
//
// 路径出身不该决定选路：能不能用由目标判定说话，快不快由速度排序说话。
// 需要更严的筛选就加目标判定（例如"正文必须包含某段字"），而不是按出身分组。
const (
	ActionDirect = "direct"
	// ActionProxy 是"交给选路模块挑一条可用路径"。阶段七之前它叫 any，
	// 面板上"任意代理"这个说法跟 direct 不成对，用户看着别扭，改成 proxy。
	ActionProxy = "proxy"
	// ActionAny 是旧写法，只用于兼容老配置读取；保存与展示一律归一成 proxy。
	ActionAny = "any"
)

// NormalizeAction 把历史写法折算成当前写法。
func NormalizeAction(a string) string {
	if a == ActionAny {
		return ActionProxy
	}
	return a
}

// DefaultTarget 是内置存活目标的固定名字（204 探活）。
const DefaultTarget = "default"

// ReservedAction 判断 action 是否是保留字（而非目标名）。
func ReservedAction(a string) bool {
	switch a {
	case ActionDirect, ActionProxy, ActionAny:
		return true
	}
	return false
}

// StringList 让 YAML 字段同时接受标量和数组。
type StringList []string

func (s *StringList) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		var v string
		if err := n.Decode(&v); err != nil {
			return err
		}
		*s = StringList{v}
	case yaml.SequenceNode:
		var v []string
		if err := n.Decode(&v); err != nil {
			return err
		}
		*s = StringList(v)
	default:
		return fmt.Errorf("第 %d 行：期望字符串或数组", n.Line)
	}
	return nil
}

// StatusSpec 是 expect_status：支持 "2xx"、单个码、数组。
type StatusSpec struct {
	Any2xx bool
	Codes  []int
}

// MarshalYAML / MarshalJSON 让写回与展示都是人能读的形态，
// 而不是 {"Any2xx":true,"Codes":null} 这种私有字段名。
func (s StatusSpec) MarshalYAML() (any, error) { return s.text(), nil }

func (s StatusSpec) MarshalJSON() ([]byte, error) { return json.Marshal(s.text()) }

// String 返回 "2xx" 或 "200" / "200,204"。
func (s StatusSpec) String() string {
	if s.Any2xx {
		return "2xx"
	}
	if len(s.Codes) == 0 {
		return ""
	}
	parts := make([]string, 0, len(s.Codes))
	for _, c := range s.Codes {
		parts = append(parts, strconv.Itoa(c))
	}
	return strings.Join(parts, ",")
}

func (s StatusSpec) text() any {
	if s.Any2xx {
		return "2xx"
	}
	switch len(s.Codes) {
	case 0:
		return ""
	case 1:
		return strconv.Itoa(s.Codes[0])
	default:
		return s.Codes
	}
}

// UnmarshalJSON 接受 "2xx"、"200"、[200,204]，也接受 null（视为 2xx）。
func (s *StatusSpec) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch t := v.(type) {
	case nil:
		*s = StatusSpec{Any2xx: true}
		return nil
	case string:
		spec, err := ParseStatus(t)
		if err != nil {
			return err
		}
		*s = spec
		return nil
	case float64:
		spec, err := ParseStatus(strconv.Itoa(int(t)))
		if err != nil {
			return err
		}
		*s = spec
		return nil
	case []any:
		parts := make([]string, 0, len(t))
		for _, it := range t {
			f, ok := it.(float64)
			if !ok {
				return fmt.Errorf("expect_status 数组只支持状态码")
			}
			parts = append(parts, strconv.Itoa(int(f)))
		}
		spec, err := ParseStatus(strings.Join(parts, ","))
		if err != nil {
			return err
		}
		*s = spec
		return nil
	}
	return fmt.Errorf("expect_status 类型不支持")
}

// ParseStatus 把表单里的 "2xx" / "200" / "200,204" 转成 StatusSpec。
func ParseStatus(raw string) (StatusSpec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "2xx") {
		return StatusSpec{Any2xx: true}, nil
	}
	var codes []int
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		code, err := strconv.Atoi(part)
		if err != nil || code < 100 || code > 599 {
			return StatusSpec{}, fmt.Errorf("expect_status 非法 %q（只支持 2xx 或 100-599 的状态码）", part)
		}
		codes = append(codes, code)
	}
	if len(codes) == 0 {
		return StatusSpec{}, fmt.Errorf("expect_status 不能为空")
	}
	return StatusSpec{Codes: codes}, nil
}

func (s *StatusSpec) UnmarshalYAML(n *yaml.Node) error {
	codes, any, err := parseStatusNode(n)
	if err != nil {
		return err
	}
	s.Codes = codes
	s.Any2xx = any
	return nil
}

func parseStatusNode(n *yaml.Node) ([]int, bool, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		var raw string
		if err := n.Decode(&raw); err != nil {
			return nil, false, err
		}
		raw = strings.TrimSpace(strings.ToLower(raw))
		if raw == "2xx" {
			return nil, true, nil
		}
		var code int
		if _, err := fmt.Sscanf(raw, "%d", &code); err != nil || code < 100 || code > 599 {
			return nil, false, fmt.Errorf("第 %d 行：expect_status 非法 %q", n.Line, raw)
		}
		return []int{code}, false, nil
	case yaml.SequenceNode:
		var list []string
		if err := n.Decode(&list); err != nil {
			return nil, false, err
		}
		var codes []int
		any := false
		for _, raw := range list {
			c, a, err := parseStatusNode(&yaml.Node{Kind: yaml.ScalarNode, Value: raw, Line: n.Line})
			if err != nil {
				return nil, false, err
			}
			any = any || a
			codes = append(codes, c...)
		}
		return codes, any, nil
	}
	return nil, false, fmt.Errorf("第 %d 行：expect_status 期望字符串或数组", n.Line)
}

// Match 是规则的匹配条件，必填：分流只看规则，不再借用目标的域名。
type Match struct {
	Type    string     `yaml:"type" json:"type"`
	Value   StringList `yaml:"value,omitempty" json:"value"`
	Resolve *bool      `yaml:"resolve,omitempty" json:"resolve,omitempty"`
}

// 规则的两个"位置"（前端叫先生效/后生效）。
//
// 规则本身是一个有序数组，顺序即优先级；group 只是让人不用手动拖到顶/底：
// 读盘时按 系统 → 先生效 → 其余 → final 做一次稳定归位，所以即使有人手改 YAML
// 把规则写乱了，运行时顺序也是确定的。
const (
	// GroupTop 表示"先生效"：排在系统规则（私网直连）之后、其余规则之前。
	GroupTop = "top"
	// GroupBottom 是缺省值：不写 group 就是"后生效"，排在 final 之前。
	GroupBottom = ""
)

// Rule 是 rules.yaml 里的一条规则。
type Rule struct {
	Name   string `yaml:"name" json:"name"`
	Match  *Match `yaml:"match,omitempty" json:"match,omitempty"`
	Action string `yaml:"action" json:"action"`
	// Group 只取 "top" 或空；空即"后生效"，所以正常配置里不会出现这个字段。
	Group string `yaml:"group,omitempty" json:"group,omitempty"`
}

// IsSystem 判断是不是锁定的系统规则：私网域名 / 私网 IP 必须最先跑，
// 否则用户把自己的规则放到最前面时，内网域名会被丢进代理。
func (r Rule) IsSystem() bool {
	if r.Match == nil || len(r.Match.Value) != 1 {
		return false
	}
	v := strings.ToLower(strings.TrimSpace(r.Match.Value[0]))
	return (r.Match.Type == "geosite" || r.Match.Type == "geoip") && v == "private"
}

// IsFinal 判断是不是兜底规则。
func (r Rule) IsFinal() bool { return r.Match != nil && r.Match.Type == "final" }

// 出厂预置的分流基线：国内直连、非国内走代理、geoip 兜底。
//
// 它们只是"新建配置时的默认值"，不是托管对象：写进 rules.yaml 之后就和用户
// 自己加的规则一样，能改匹配值/动作、能改名字、能删、能挪到「先生效」。
// 加载时既不会补回来，也不会强行改回后生效——删掉的规则就是要它不再生效。
//
// 出厂模板里已经带了这几条（internal/assets/templates/rules/rules.yaml），
// 这里的副本只用于"文件缺失时补齐出厂规则集"这一种场景。
var defaultRules = []Rule{
	{Name: "apple-cn", Match: &Match{Type: "geosite", Value: StringList{"apple@cn"}}, Action: ActionDirect},
	{Name: "google-cn", Match: &Match{Type: "geosite", Value: StringList{"google@cn"}}, Action: ActionDirect},
	{Name: "microsoft-cn", Match: &Match{Type: "geosite", Value: StringList{"microsoft@cn"}}, Action: ActionDirect},
	{Name: "games-cn", Match: &Match{Type: "geosite", Value: StringList{"category-games@cn"}}, Action: ActionDirect},
	{Name: "cn-site", Match: &Match{Type: "geosite", Value: StringList{"cn"}}, Action: ActionDirect},
	{Name: "non-cn", Match: &Match{Type: "geosite", Value: StringList{"geolocation-!cn"}}, Action: ActionProxy},
	{Name: "cn-ip", Match: &Match{Type: "geoip", Value: StringList{"cn"}, Resolve: boolPtr(true)}, Action: ActionDirect},
}

// DefaultRules 返回出厂预置规则的一份拷贝（不含私网系统规则与 final）。
func DefaultRules() []Rule {
	out := make([]Rule, 0, len(defaultRules))
	for _, r := range defaultRules {
		c := r
		if r.Match != nil {
			m := *r.Match
			m.Value = append(StringList(nil), r.Match.Value...)
			c.Match = &m
		}
		out = append(out, c)
	}
	return out
}

// EnsureDefaults 只在"规则文件缺失/一条规则都没有"时补上出厂预置规则。
//
// 注意它不会补回用户删掉的单条规则：预置规则写进文件之后就是普通规则，
// 删了就是删了，重启也不复活。
func (f *RulesFile) EnsureDefaults() bool {
	if f == nil || len(f.Rules) > 0 {
		return false
	}
	sys := []Rule{
		{Name: "private", Match: &Match{Type: "geosite", Value: StringList{"private"}}, Action: ActionDirect},
		{Name: "private-ip", Match: &Match{Type: "geoip", Value: StringList{"private"}}, Action: ActionDirect},
	}
	f.Rules = append(append(sys, DefaultRules()...), Rule{Name: "final", Match: &Match{Type: "final"}, Action: ActionProxy})
	return true
}

func boolPtr(b bool) *bool { return &b }

// Normalize 按 系统 → 先生效 → 后生效 → final 稳定归位，返回是否发生了调整。
func (f *RulesFile) Normalize() bool {
	if f == nil || len(f.Rules) == 0 {
		return false
	}
	var sys, top, rest, fin []Rule
	for _, r := range f.Rules {
		switch {
		case r.IsFinal():
			fin = append(fin, r)
		case r.IsSystem():
			sys = append(sys, r)
		case r.Group == GroupTop:
			top = append(top, r)
		default:
			rest = append(rest, r)
		}
	}
	out := make([]Rule, 0, len(f.Rules))
	out = append(out, sys...)
	out = append(out, top...)
	out = append(out, rest...)
	out = append(out, fin...)
	changed := false
	for i := range out {
		if out[i].Name != f.Rules[i].Name {
			changed = true
			break
		}
	}
	f.Rules = out
	return changed
}

// RulesFile 是 rules/rules.yaml。
type RulesFile struct {
	Version int    `yaml:"version" json:"version"`
	Rules   []Rule `yaml:"rules" json:"rules"`
}

// Check 是目标判定链里的一项。判定按声明顺序执行，第一个不满足即判失败，
// 失败原因写该检查的 Label（留空则用类型默认文案）。
//
// 只有三种类型，覆盖现阶段所有站点的差别：
//   - status：期望状态码（也接受顶层 expect_status，等价于把它放第一位）
//   - body：正文特征串，Not=true 表示"不能包含"（X 的年龄墙、Gemini 的地区提示都走它）
//   - region：出口国家白名单，Source 决定"问谁要地区"
type Check struct {
	Type   string     `yaml:"type" json:"type"`
	Value  string     `yaml:"value,omitempty" json:"value,omitempty"`
	Not    bool       `yaml:"not,omitempty" json:"not,omitempty"`
	Allow  StringList `yaml:"allow,omitempty" json:"allow,omitempty"`
	Source string     `yaml:"source,omitempty" json:"source,omitempty"`
	Label  string     `yaml:"label,omitempty" json:"label,omitempty"`
}

// 检查类型。
const (
	CheckStatus = "status"
	CheckBody   = "body"
	CheckRegion = "region"
)

// 地区来源。
const (
	// RegionSourceTrace 问 Cloudflare 的 trace 端点，几百字节，通用。
	RegionSourceTrace = "cf-trace"
	// RegionSourceGemini 直接问 Gemini"你把我当哪国"，判定方就是站点自己。
	RegionSourceGemini = "gemini-rpc"
)

// Target 是 rules/targets.yaml 里的一个探测目标。
//
// 阶段六把判定从"每站一个专属开关"改成"通用检查链"：
// 加一个站点只需要写 url + 几条 check，不再改代码。
type Target struct {
	Name    string `yaml:"name" json:"name"`
	Builtin bool   `yaml:"builtin" json:"builtin"`
	URL     string `yaml:"url" json:"url"`
	// Fallback 是备用端点：主 URL 失败时再试，任一满足即算通过。
	// 存活目标用它实现"主端点优先、备用端点兜底"。
	Fallback       StringList `yaml:"fallback,omitempty" json:"fallback,omitempty"`
	ExpectStatus   StatusSpec `yaml:"expect_status" json:"expect_status"`
	Checks         []Check    `yaml:"checks,omitempty" json:"checks,omitempty"`
	FollowRedirect *bool      `yaml:"follow_redirect,omitempty" json:"follow_redirect,omitempty"`
	DownloadURL    string     `yaml:"download_url,omitempty" json:"download_url,omitempty"`
	// DownloadBytes 是下载测速的上限，支持 "4MB" 这种带单位的写法，
	// 默认 1 MiB；服务器不支持 Range 时靠它截断。
	DownloadBytes config.ByteSize `yaml:"download_bytes,omitempty" json:"download_bytes,omitempty"`
	// Headers 是探测时带的请求头，值支持 `@file:/path`。
	Headers  map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	Timeout  config.Duration   `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	Interval config.Duration   `yaml:"interval,omitempty" json:"interval,omitempty"`
	// Budget 是本轮最多测几条路径（0 用全局默认）。
	Budget int `yaml:"budget,omitempty" json:"budget,omitempty"`
	// MinHealthy 是"够用就停"的门槛：本轮已有这么多条通过，就不再往后续候选发请求（0 用全局默认 3）。
	MinHealthy int               `yaml:"min_healthy,omitempty" json:"min_healthy,omitempty"`
	Enabled    *bool             `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	set        map[string]string // 记录显式出现的字段，用于 default 的约束
}

// UnmarshalYAML 记录显式出现过的字段（default 的 enabled 约束要用），
// 并顺手拒绝已经下线的 domains 字段：域名归谁管只由分流规则的 match 决定，
// 这里静默忽略等于悄悄改选路，宁可直接报错。
func (t *Target) UnmarshalYAML(n *yaml.Node) error {
	type plain Target
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*t = Target(p)
	t.set = map[string]string{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i].Value
		if key == "domains" {
			return fmt.Errorf("target %s: domains 已移除，这些域名请写进分流规则的 match", p.Name)
		}
		t.set[key] = n.Content[i+1].Value
	}
	return nil
}

// TargetsFile 是 rules/targets.yaml。
type TargetsFile struct {
	Version int      `yaml:"version" json:"version"`
	Targets []Target `yaml:"targets" json:"targets"`
}

// RuleSets 是 rules/rulesets.yaml，只描述数据源。
type RuleSets struct {
	Version         int             `yaml:"version" json:"version"`
	RefreshInterval config.Duration `yaml:"refresh_interval" json:"refresh_interval"`
	GeositeURL      string          `yaml:"geosite_url" json:"geosite_url"`
	GeoIPURL        string          `yaml:"geoip_url" json:"geoip_url"`
}

// IsEnabled 按 enabled 默认 true 判断。
func (t *Target) IsEnabled() bool { return t.Enabled == nil || *t.Enabled }

// HasDownload 表示这个目标要做吞吐测速。
func (t *Target) HasDownload() bool { return t.DownloadURL != "" }

// Endpoints 返回主端点与备用端点，供"任一通过即通过"使用。
func (t *Target) Endpoints() []string {
	out := make([]string, 0, 1+len(t.Fallback))
	if t.URL != "" {
		out = append(out, t.URL)
	}
	for _, u := range t.Fallback {
		if strings.TrimSpace(u) != "" {
			out = append(out, u)
		}
	}
	return out
}

// FollowsRedirect 按 follow_redirect 默认 true 判断。
func (t *Target) FollowsRedirect() bool { return t.FollowRedirect == nil || *t.FollowRedirect }

func loadYAML(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

// LoadRules 读 rules.yaml。
func LoadRules(path string) (*RulesFile, error) {
	f := &RulesFile{}
	if err := loadYAML(path, f); err != nil {
		return nil, err
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("%s: 不支持的 version %d", path, f.Version)
	}
	// 归位放在读盘这一层：运行时、校验、热加载看到的都是同一份顺序，
	// 前端不用保证"写盘顺序一定正确"，手改 YAML 也不会把优先级搞乱。
	// 只有文件里一条规则都没有时才铺出厂预置，删掉的规则不会在这里复活。
	f.EnsureDefaults()
	f.Normalize()
	return f, nil
}

// SaveRules 把规则写回 rules.yaml，写之前先归位：
// 文件里的顺序就是页面顺序，用户手工看配置时不会被 系统/先生效/后生效 搞混。
func SaveRules(path string, f *RulesFile) error {
	f.Normalize()
	raw, err := yaml.Marshal(f)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// LoadTargets 读 targets.yaml。
func LoadTargets(path string) (*TargetsFile, error) {
	f := &TargetsFile{}
	if err := loadYAML(path, f); err != nil {
		return nil, err
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("%s: 不支持的 version %d", path, f.Version)
	}
	return f, nil
}

// LoadRuleSets 读 rulesets.yaml；文件缺失时返回带默认 URL 的空配置。
func LoadRuleSets(path string) (*RuleSets, error) {
	f := &RuleSets{}
	if err := loadYAML(path, f); err != nil {
		if os.IsNotExist(err) {
			return &RuleSets{Version: 1, RefreshInterval: config.Duration(168 * 3600 * 1e9)}, nil
		}
		return nil, err
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("%s: 不支持的 version %d", path, f.Version)
	}
	return f, nil
}

// validateURL 要求完整 URL 且带 scheme。
func validateURL(field, raw string) error {
	if raw == "" {
		return fmt.Errorf("%s 不能为空", field)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%s: 只支持 http/https，当前 %q", field, u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("%s: 缺少主机", field)
	}
	return nil
}

// validateTargets 校验目标：名字唯一、default 必在、字段合法。
func validateTargets(f *TargetsFile) (map[string]*Target, error) {
	if f == nil || len(f.Targets) == 0 {
		return nil, fmt.Errorf("targets 不能为空，至少需要内置的 default")
	}
	out := make(map[string]*Target, len(f.Targets))
	var def *Target
	for i := range f.Targets {
		t := &f.Targets[i]
		if t.Name == "" {
			return nil, fmt.Errorf("targets[%d]: name 不能为空", i)
		}
		if ReservedAction(t.Name) || t.Name == ActionDirect {
			return nil, fmt.Errorf("target 名 %q 与保留字冲突", t.Name)
		}
		if _, dup := out[t.Name]; dup {
			return nil, fmt.Errorf("target 名重复：%s", t.Name)
		}
		if err := validateURL("target "+t.Name+" 的 url", t.URL); err != nil {
			return nil, err
		}
		for _, u := range t.Fallback {
			if err := validateURL("target "+t.Name+" 的 fallback", u); err != nil {
				return nil, err
			}
		}
		if t.Name == DefaultTarget {
			def = t
			if !t.Builtin {
				return nil, fmt.Errorf("default 必须带 builtin: true")
			}
			if _, ok := t.set["enabled"]; ok && !t.IsEnabled() {
				return nil, fmt.Errorf("default 不允许禁用")
			}
		} else if t.Builtin {
			return nil, fmt.Errorf("只有 default 可以设置 builtin: true（%s）", t.Name)
		}
		if t.DownloadURL != "" {
			if err := validateURL("target "+t.Name+" 的 download_url", t.DownloadURL); err != nil {
				return nil, err
			}
		}
		if t.DownloadBytes < 0 {
			return nil, fmt.Errorf("target %s: download_bytes 不能为负", t.Name)
		}
		if t.Budget < 0 {
			return nil, fmt.Errorf("target %s: budget 不能为负", t.Name)
		}
		if t.MinHealthy < 0 {
			return nil, fmt.Errorf("target %s: min_healthy 不能为负", t.Name)
		}
		if t.Timeout.Std() < 0 {
			return nil, fmt.Errorf("target %s: timeout 不能为负", t.Name)
		}
		if t.Interval.Std() < 0 {
			return nil, fmt.Errorf("target %s: interval 不能为负", t.Name)
		}
		for i, c := range t.Checks {
			switch c.Type {
			case CheckStatus:
				if _, err := ParseStatus(c.Value); err != nil {
					return nil, fmt.Errorf("target %s: checks[%d] 的状态 %q 无法解析", t.Name, i, c.Value)
				}
			case CheckBody:
				if strings.TrimSpace(c.Value) == "" {
					return nil, fmt.Errorf("target %s: checks[%d] 的正文特征不能为空", t.Name, i)
				}
			case CheckRegion:
				if len(c.Allow) == 0 {
					return nil, fmt.Errorf("target %s: checks[%d] 必须给 allow 列表", t.Name, i)
				}
				for _, cc := range c.Allow {
					v := strings.ToUpper(strings.TrimSpace(cc))
					if len(v) != 2 || v[0] < 'A' || v[0] > 'Z' || v[1] < 'A' || v[1] > 'Z' {
						return nil, fmt.Errorf("target %s: checks[%d] 的地区只支持两位国家码（如 US、JP），得到 %q", t.Name, i, cc)
					}
				}
				switch c.Source {
				case "", RegionSourceTrace, RegionSourceGemini:
				default:
					return nil, fmt.Errorf("target %s: checks[%d] 的地区来源只支持 %s / %s，得到 %q",
						t.Name, i, RegionSourceTrace, RegionSourceGemini, c.Source)
				}
			default:
				return nil, fmt.Errorf("target %s: checks[%d] 的类型只支持 status/body/region，得到 %q", t.Name, i, c.Type)
			}
		}
		for k, v := range t.Headers {
			if strings.TrimSpace(k) == "" {
				return nil, fmt.Errorf("target %s: headers 里有空的名字", t.Name)
			}
			if strings.ContainsAny(k, "\r\n:") {
				return nil, fmt.Errorf("target %s: headers 名字 %q 不能含冒号或换行", t.Name, k)
			}
			if strings.ContainsAny(v, "\r\n") {
				return nil, fmt.Errorf("target %s: headers[%s] 的值不能含换行", t.Name, k)
			}
		}
		out[t.Name] = t
	}
	if def == nil {
		return nil, fmt.Errorf("缺少内置目标 default")
	}
	return out, nil
}

// ValidateTargetsFile 做目标文件的语义校验（名字唯一、default 约束）。
// 写接口必须调用它：只解析 YAML 是不够的，一份语法正确但语义错误的 targets.yaml
// 会让进程下次启动直接失败。
func ValidateTargetsFile(f *TargetsFile) error {
	_, err := validateTargets(f)
	return err
}

// ValidateRulesFile 做规则文件的语义校验，需要目标集合来判断 action 指向的 target 是否存在。
func ValidateRulesFile(rf *RulesFile, tf *TargetsFile) error {
	targets, err := validateTargets(tf)
	if err != nil {
		return err
	}
	return validateRules(rf, targets)
}

// validateRules 校验规则：名字唯一、action 可解析、final 最后、顺序硬性要求。
func validateRules(f *RulesFile, targets map[string]*Target) error {
	if f == nil {
		return fmt.Errorf("规则文件缺失")
	}
	if len(f.Rules) == 0 {
		return fmt.Errorf("rules 不能为空，至少需要一条 final")
	}
	names := map[string]bool{}
	geoipResolveIdx := -1
	geoCNBefore := -1
	for i, r := range f.Rules {
		where := fmt.Sprintf("rules[%d](%s)", i, r.Name)
		if r.Name == "" {
			return fmt.Errorf("%s: name 不能为空", where)
		}
		if names[r.Name] {
			return fmt.Errorf("规则名重复：%s", r.Name)
		}
		names[r.Name] = true
		if r.Action == "" {
			return fmt.Errorf("%s: action 不能为空", where)
		}
		if !ReservedAction(r.Action) && r.Action != ActionDirect {
			if _, ok := targets[r.Action]; !ok {
				return fmt.Errorf("%s: action %q 不是保留字也不是已定义 target", where, r.Action)
			}
		}
		if r.Match == nil {
			// match 曾经可以省略，靠 action 所指目标的 domains 兜住匹配；
			// domains 已移除，省略 match 的规则不会有任何命中可能，直接拒掉。
			return fmt.Errorf("%s: 必须写 match，省略 match 的旧写法已移除", where)
		}
		if r.Group != "" && r.Group != GroupTop {
			return fmt.Errorf("%s: group 只能是 top 或留空（留空 = 后生效），当前是 %q", where, r.Group)
		}
		if r.Group == GroupTop && r.IsSystem() {
			// 系统规则本来就固定在最前，标记成"先生效"只会让人以为它可以被挪走。
			return fmt.Errorf("%s: 私网规则是固定在最前的系统规则，不能设置 group", where)
		}
		if r.Group == GroupTop && r.IsFinal() {
			return fmt.Errorf("%s: final 固定最后，不能设置 group", where)
		}
		m := r.Match
		switch m.Type {
		case "geosite", "geoip":
			// UI 的分类选择器是多选，这里必须允许多值（按 OR 匹配）；
			// 早期只允许一个值，勾两个分类保存就被拒绝。
			if len(m.Value) == 0 {
				return fmt.Errorf("%s: match.type=%s 至少要选一个 value", where, m.Type)
			}
			for _, v := range m.Value {
				if strings.TrimSpace(v) == "" {
					return fmt.Errorf("%s: match.type=%s 存在空 value", where, m.Type)
				}
			}
		case "domain", "domain_list", "ip_cidr":
			// domain 与 domain_list 语义完全一样（都按域名集合匹配，含子域），
			// 早期把 domain 限成一个值、domain_list 允许多个，UI 上是两个选项、
			// 用户问"这俩是不是重复"——确实重复。这里统一允许多值，
			// domain_list 仅作为历史写法保留。
			if len(m.Value) == 0 {
				return fmt.Errorf("%s: match.type=%s 的 value 不能为空", where, m.Type)
			}
		case "final":
			if i != len(f.Rules)-1 {
				return fmt.Errorf("%s: final 必须排在最后", where)
			}
		default:
			return fmt.Errorf("%s: 未知 match.type %q", where, m.Type)
		}
		if m.Type == "ip_cidr" {
			for _, c := range m.Value {
				if _, err := netip.ParsePrefix(strings.TrimSpace(c)); err != nil {
					return fmt.Errorf("%s: 非法 CIDR %q", where, c)
				}
			}
		}
		if m.Resolve != nil && *m.Resolve && m.Type != "geoip" && m.Type != "ip_cidr" {
			return fmt.Errorf("%s: resolve 只对 geoip / ip_cidr 有效", where)
		}
		// 这条顺序要求只对同一优先级段内的规则有意义。内置的 geolocation-!cn
		// 是代码托管的固定位置，用户在「先生效」里加的 geoip+resolve 规则必然排在
		// 它前面，而且没有地方可以"挪到后面"——所以不能判成错误，否则用户在自己
		// 那一组里加一条 geoip 规则就永远保存不了。
		if m.Type == "geoip" && m.Resolve != nil && *m.Resolve && geoipResolveIdx < 0 && r.Group != GroupTop {
			geoipResolveIdx = i
		}
		if m.Type == "geosite" && m.Value[0] == "geolocation-!cn" && geoCNBefore < 0 {
			geoCNBefore = i
		}
	}
	last := f.Rules[len(f.Rules)-1]
	if last.Match == nil || last.Match.Type != "final" {
		return fmt.Errorf("最后一条规则必须是 final")
	}
	if geoipResolveIdx >= 0 && (geoCNBefore < 0 || geoCNBefore > geoipResolveIdx) {
		return fmt.Errorf("geosite:geolocation-!cn 必须排在需要 resolve 的 geoip 规则之前")
	}
	return nil
}

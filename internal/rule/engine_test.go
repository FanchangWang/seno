package rule

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("写 %s: %v", name, err)
	}
	return p
}

func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	targets := write(t, dir, "targets.yaml", `
version: 1
targets:
  - name: default
    builtin: true
    url: https://www.google.com/generate_204
    expect_status: [204]
  - name: porn
    url: https://abc.com/
`)
	rules := write(t, dir, "rules.yaml", `
version: 1
rules:
  - { name: private, match: { type: geosite, value: private }, action: direct }
  - { name: private-ip, match: { type: geoip, value: private }, action: direct }
  - { name: porn-action, match: { type: domain_list, value: ["abc.com", "ddd.com"] }, action: porn }
  - { name: inline, match: { type: domain_list, value: ["inline.test", "*.wild.test"] }, action: any }
  - { name: final, match: { type: final }, action: any }
`)
	sets := write(t, dir, "rulesets.yaml", "version: 1\n")
	e, err := New(Options{
		RulesPath: rules, TargetsPath: targets, RuleSetsPath: sets,
		DataDir: dir,
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(e.Close)
	return e
}

func TestEngineDecision(t *testing.T) {
	e := newTestEngine(t)
	// 阶段六删掉了档位：decision 只给出"去哪个目标"，怎么选路交给速度排序。
	cases := []struct {
		host   string
		rule   string
		direct bool
		target string
	}{
		{"localhost", "private", true, ""},
		{"192.168.1.1", "private-ip", true, ""},
		{"abc.com", "porn-action", false, "porn"},
		{"x.ddd.com", "porn-action", false, "porn"},
		{"inline.test", "inline", false, DefaultTarget},
		{"a.wild.test", "inline", false, DefaultTarget},
		{"example.org", "final", false, DefaultTarget},
	}
	for _, c := range cases {
		var ip netip.Addr
		if a, err := netip.ParseAddr(c.host); err == nil {
			ip = a
		}
		d, err := e.Decision(context.Background(), c.host, ip)
		if err != nil {
			t.Errorf("%s: %v", c.host, err)
			continue
		}
		if d.Rule != c.rule || d.Direct != c.direct || d.Target != c.target {
			t.Errorf("%s: got rule=%s direct=%v target=%s, want rule=%s direct=%v target=%s",
				c.host, d.Rule, d.Direct, d.Target, c.rule, c.direct, c.target)
		}
	}
}

func TestValidateRejectsBadOrder(t *testing.T) {
	dir := t.TempDir()
	targets := write(t, dir, "targets.yaml", `
version: 1
targets:
  - { name: default, builtin: true, url: "https://www.google.com/generate_204" }
`)
	rules := write(t, dir, "rules.yaml", `
version: 1
rules:
  - { name: cn-ip, match: { type: geoip, value: cn, resolve: true }, action: direct }
  - { name: non-cn, match: { type: geosite, value: "geolocation-!cn" }, action: any }
  - { name: final, match: { type: final }, action: any }
`)
	// 预置规则不再由代码托管，文件里的顺序就是生效顺序：
	// 后生效段里把 geoip resolve 摆在 geolocation-!cn 前面属于真的写错了，应当拒绝。
	if _, err := New(Options{
		RulesPath: rules, TargetsPath: targets,
		RuleSetsPath: write(t, dir, "rulesets.yaml", "version: 1\n"),
		DataDir:      dir,
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}); err == nil {
		t.Fatal("后生效段里的乱序应当被拒绝")
	}

	// 「先生效」里用户自己加的 geoip+resolve 也允许保存：
	// 它排在所有后生效规则之前，前面没有 geolocation-!cn 可被它抢。
	rules2 := write(t, dir, "rules-top.yaml", `
version: 1
rules:
  - { name: my-ip, match: { type: geoip, value: cn, resolve: true }, action: direct, group: top }
  - { name: final, match: { type: final }, action: any }
`)
	if _, err := New(Options{
		RulesPath: rules2, TargetsPath: targets,
		RuleSetsPath: write(t, dir, "rulesets.yaml", "version: 1\n"),
		DataDir:      dir,
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}); err != nil {
		t.Fatalf("先生效里的 geoip resolve 规则不该被拒绝：%v", err)
	}
}

// 后生效段里 geoip resolve 排在 geolocation-!cn 之前要报错。
func TestValidateBadOrderInSameGroup(t *testing.T) {
	f := &RulesFile{Rules: []Rule{
		{Name: "my-ip", Match: m("geoip", "cn", true), Action: "direct"},
		{Name: "non-cn", Match: m("geosite", "geolocation-!cn", false), Action: "proxy"},
		{Name: "final", Match: &Match{Type: "final"}, Action: "proxy"},
	}}
	err := validateRules(f, nil)
	if err == nil {
		t.Fatal("同组内 geoip resolve 排在 geolocation-!cn 之前应报错")
	}
}

func TestValidateRejectsReservedTargetName(t *testing.T) {
	dir := t.TempDir()
	targets := write(t, dir, "targets.yaml", `
version: 1
targets:
  - { name: default, builtin: true, url: "https://www.google.com/generate_204" }
  - { name: any, url: "https://abc.com/" }
`)
	_, err := New(Options{
		RulesPath:    write(t, dir, "rules.yaml", "version: 1\nrules:\n  - { name: final, match: { type: final }, action: any }\n"),
		TargetsPath:  targets,
		RuleSetsPath: write(t, dir, "rulesets.yaml", "version: 1\n"),
		DataDir:      dir,
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		t.Fatal("目标名与保留字冲突应报错")
	}
}

// domains 已下线：还留着这个字段的配置要在加载时报错，
// 静默忽略等于悄悄把域名从某条规则里摘掉。
func TestTargetsRejectsDomainsField(t *testing.T) {
	dir := t.TempDir()
	p := write(t, dir, "targets.yaml", `
version: 1
targets:
  - name: default
    builtin: true
    url: https://www.google.com/generate_204
  - name: ytb
    url: https://www.youtube.com/
    domains: ["full:dl.google.com"]
`)
	if _, err := LoadTargets(p); err == nil {
		t.Fatal("带 domains 的目标配置应当被拒绝")
	}
}

// 省略 match 过去靠目标的 domains 兜底，现在没有东西可兜，必须在校验阶段拒掉。
func TestRulesRejectsMissingMatch(t *testing.T) {
	tf := &TargetsFile{Targets: []Target{
		{Name: "default", Builtin: true, URL: "https://www.google.com/generate_204"},
		{Name: "ytb", URL: "https://www.youtube.com/"},
	}}
	f := &RulesFile{Rules: []Rule{
		{Name: "ytb", Action: "ytb"},
		{Name: "final", Match: &Match{Type: "final"}, Action: "proxy"},
	}}
	if err := ValidateRulesFile(f, tf); err == nil {
		t.Fatal("省略 match 的规则应当被拒绝")
	}
}

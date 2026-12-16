package rule

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"testing"
)

// 一条规则勾多个 geosite / geoip 分类：校验必须放行，匹配按 OR、解析只做一次。
func TestMultiValueGeoRules(t *testing.T) {
	dir := t.TempDir()
	targets := write(t, dir, "targets.yaml", `
version: 1
targets:
  - { name: default, builtin: true, url: "https://www.google.com/generate_204" }
`)
	rules := write(t, dir, "rules.yaml", `
version: 1
rules:
  - { name: lan, match: { type: geosite, value: ["private", "does-not-exist"] }, action: direct }
  - { name: lan-ip, match: { type: geoip, value: ["private", "also-missing"] }, action: direct }
  - { name: final, match: { type: final }, action: any }
`)
	sets := write(t, dir, "rulesets.yaml", "version: 1\n")
	e, err := New(Options{
		RulesPath: rules, TargetsPath: targets, RuleSetsPath: sets,
		DataDir: dir,
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("多值 geosite/geoip 应通过校验: %v", err)
	}
	defer e.Close()

	if d, err := e.Decision(context.Background(), "localhost", netip.Addr{}); err != nil {
		t.Fatal(err)
	} else if d.Rule != "lan" || !d.Direct {
		t.Fatalf("localhost 应命中 lan（多值里的 private），实际 rule=%s direct=%v", d.Rule, d.Direct)
	}

	ip := netip.MustParseAddr("10.1.2.3")
	if d, err := e.Decision(context.Background(), "10.1.2.3", ip); err != nil {
		t.Fatal(err)
	} else if d.Rule != "lan-ip" || !d.Direct {
		t.Fatalf("10.1.2.3 应命中 lan-ip（多值里的 private），实际 rule=%s direct=%v", d.Rule, d.Direct)
	}

	if d, err := e.Decision(context.Background(), "example.org", netip.Addr{}); err != nil {
		t.Fatal(err)
	} else if d.Rule != "final" {
		t.Fatalf("example.org 应落到 final，实际 %s", d.Rule)
	}
}

func TestValidateRejectsEmptyGeoValue(t *testing.T) {
	tf := &TargetsFile{
		Version: 1,
		Targets: []Target{{Name: "default", Builtin: true, URL: "https://www.google.com/generate_204"}},
	}
	rf := &RulesFile{Version: 1, Rules: []Rule{
		{Name: "bad", Match: &Match{Type: "geosite"}, Action: ActionDirect},
		{Name: "final", Match: &Match{Type: "final"}, Action: ActionAny},
	}}
	if err := ValidateRulesFile(rf, tf); err == nil {
		t.Fatal("geosite 没有 value 时应被拒绝")
	}
}

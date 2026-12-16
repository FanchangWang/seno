package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	goodConfig = `version: 1
listen:
  mixed: "127.0.0.1:7890"
  api: "127.0.0.1:9090"
  api_token: ""
dns:
  servers: ["223.5.5.5"]
`
	goodTargets = `version: 1
targets:
  - name: default
    builtin: true
    url: https://www.google.com/generate_204
    expect_status: "204"
    interval: 10m
`
	goodRules = `version: 1
rules:
  - name: final
    match:
      type: final
    action: proxy
`
	goodSets = `version: 1
refresh_interval: 168h
geosite_url: https://example.com/geosite.dat
geoip_url: https://example.com/geoip.dat
`
	goodSources = `version: 1
sources:
  - id: demo
    type: raw
    url: https://example.com/sub
    interval: 6h
    enabled: true
`
)

func selfHealRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"config.yaml":          goodConfig,
		"rules/targets.yaml":   goodTargets,
		"rules/rules.yaml":     goodRules,
		"rules/rulesets.yaml":  goodSets,
		"sources/sources.yaml": goodSources,
	}
	for rel, body := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCheckAndHealRollsBack(t *testing.T) {
	root := selfHealRoot(t)
	rules := filepath.Join(root, "rules", "rules.yaml")
	// 上一版备份是好的，当前文件被改坏了
	if err := os.WriteFile(rules+".bak", []byte(goodRules), 0o644); err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(goodRules, "action: proxy", "action: 不存在", 1)
	if err := os.WriteFile(rules, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, healed := checkAndHeal(filepath.Join(root, "config.yaml"))
	if !rep.OK {
		t.Fatalf("回滚后应当通过：%+v", rep.Issues)
	}
	if len(healed) != 1 || healed[0] != "rules/rules.yaml" {
		t.Fatalf("应当只回滚 rules/rules.yaml，实际 %v", healed)
	}
	after, err := os.ReadFile(rules)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != goodRules {
		t.Fatal("回滚后文件内容应当等于上一版")
	}
}

func TestCheckAndHealKeepsBrokenWhenNoBackup(t *testing.T) {
	root := selfHealRoot(t)
	rules := filepath.Join(root, "rules", "rules.yaml")
	broken := strings.Replace(goodRules, "action: proxy", "action: 不存在", 1)
	if err := os.WriteFile(rules, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, healed := checkAndHeal(filepath.Join(root, "config.yaml"))
	if rep.OK {
		t.Fatal("没有备份时应当保持报错")
	}
	if len(healed) != 0 {
		t.Fatalf("不应有回滚动作，实际 %v", healed)
	}
	after, err := os.ReadFile(rules)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != broken {
		t.Fatal("没有备份时不能改动用户文件")
	}
}

// 好坏文件都有 .bak 时，只许动坏掉的那份：把好的 targets.yaml 换成旧版
// 会引入新的不一致（真机踩过：旧 targets 少一个规则引用的目标，回滚后
// 错误数没降，回滚被判定失败）。
func TestCheckAndHealOnlyTouchesBrokenFiles(t *testing.T) {
	root := selfHealRoot(t)
	rules := filepath.Join(root, "rules", "rules.yaml")
	targets := filepath.Join(root, "rules", "targets.yaml")

	// 好的 targets.yaml 配一份内容不同的旧备份：它本身能通过体检，
	// 回滚逻辑不该拿它当回滚对象。
	oldTargets := goodTargets + "# 旧版备份\n"
	if err := os.WriteFile(targets+".bak", []byte(oldTargets), 0o644); err != nil {
		t.Fatal(err)
	}
	// 给 targets 记一条哨兵：回滚后内容必须原样保留
	sentinel := goodTargets + "# sentinel\n"
	if err := os.WriteFile(targets, []byte(sentinel), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(rules+".bak", []byte(goodRules), 0o644); err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(goodRules, "action: proxy", "action: 不存在", 1)
	if err := os.WriteFile(rules, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, healed := checkAndHeal(filepath.Join(root, "config.yaml"))
	if !rep.OK {
		t.Fatalf("回滚 rules 后应当通过：%+v", rep.Issues)
	}
	if len(healed) != 1 || healed[0] != "rules/rules.yaml" {
		t.Fatalf("只应回滚 rules/rules.yaml，实际 %v", healed)
	}
	after, err := os.ReadFile(targets)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != sentinel {
		t.Fatal("体检通过的文件不该被备份覆盖")
	}
}

// 备份也坏的：回滚后错误没变少，必须把原文件放回去——
// 否则用户刚写的内容会被一份更旧的坏备份顶掉。
func TestCheckAndHealRestoresWhenBackupAlsoBroken(t *testing.T) {
	root := selfHealRoot(t)
	rules := filepath.Join(root, "rules", "rules.yaml")
	current := strings.Replace(goodRules, "action: proxy", "action: 当前坏值", 1)
	older := strings.Replace(goodRules, "action: proxy", "action: 备份也坏", 1)
	if err := os.WriteFile(rules, []byte(current), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rules+".bak", []byte(older), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, healed := checkAndHeal(filepath.Join(root, "config.yaml"))
	if rep.OK {
		t.Fatal("应当保持报错")
	}
	if len(healed) != 0 {
		t.Fatalf("回滚没救回来就不该算成功，实际 %v", healed)
	}
	after, err := os.ReadFile(rules)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != current {
		t.Fatalf("用户当前的文件应当被放回，实际内容变了:\n%s", after)
	}
}

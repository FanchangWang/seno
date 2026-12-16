package checks

import (
	"os"
	"path/filepath"
	"testing"
)

const minimalConfig = `version: 1
listen:
  mixed: "127.0.0.1:7890"
  api: "127.0.0.1:9090"
  api_token: ""
dns:
  servers: ["223.5.5.5"]
`

const minimalTargets = `version: 1
targets:
  - name: default
    builtin: true
    url: https://www.google.com/generate_204
    expect_status: "204"
    interval: 10m
`

const minimalRules = `version: 1
rules:
  - name: final
    match:
      type: final
    action: proxy
`

const minimalSets = `version: 1
refresh_interval: 168h
geosite_url: https://example.com/geosite.dat
geoip_url: https://example.com/geoip.dat
`

const minimalSources = `version: 1
sources:
  - id: demo
    type: raw
    url: https://example.com/sub
    interval: 6h
    enabled: true
`

func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func healthyRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, "config.yaml", minimalConfig)
	writeFile(t, root, "rules/targets.yaml", minimalTargets)
	writeFile(t, root, "rules/rules.yaml", minimalRules)
	writeFile(t, root, "rules/rulesets.yaml", minimalSets)
	writeFile(t, root, "sources/sources.yaml", minimalSources)
	return root
}

func TestRunHealthy(t *testing.T) {
	root := healthyRoot(t)
	rep := Run(filepath.Join(root, "config.yaml"))
	if !rep.OK {
		t.Fatalf("应当通过，实际 %d 个错误: %+v", rep.Errors, rep.Issues)
	}
	if len(rep.Items) != 5 {
		t.Fatalf("应当检查 5 份文件，实际 %d", len(rep.Items))
	}
}

// 规则引用不存在的 target 是最常见的"手改坏"，必须报在 rules.yaml 上，
// 而不是含糊地说"启动失败"。
func TestRunBrokenRuleAction(t *testing.T) {
	root := healthyRoot(t)
	writeFile(t, root, "rules/rules.yaml", `version: 1
rules:
  - name: tg
    match:
      type: geosite
      value: ["telegram"]
    action: telegram
  - name: final
    match:
      type: final
    action: proxy
`)
	rep := Run(filepath.Join(root, "config.yaml"))
	if rep.OK {
		t.Fatal("应当报错")
	}
	if rep.Errors != 1 {
		t.Fatalf("期望 1 个错误，实际 %d：%+v", rep.Errors, rep.Issues)
	}
	if rep.Issues[0].File != "rules/rules.yaml" {
		t.Fatalf("错误应当落在 rules/rules.yaml，实际 %s", rep.Issues[0].File)
	}
}

// 主配置坏了也要继续检查其余文件：否则用户修好一处、重启、再看到下一处。
func TestRunContinuesAfterConfigError(t *testing.T) {
	root := healthyRoot(t)
	writeFile(t, root, "config.yaml", "version: 1\nlisten:\n  mixed: \"不是地址\"\n")
	writeFile(t, root, "rules/rules.yaml", `version: 1
rules:
  - name: bad
    match:
      type: geosite
      value: ["x"]
    action: nope
  - name: final
    match:
      type: final
    action: proxy
`)
	rep := Run(filepath.Join(root, "config.yaml"))
	if rep.OK {
		t.Fatal("应当报错")
	}
	if rep.Errors < 2 {
		t.Fatalf("主配置与规则应当各报一条，实际 %d：%+v", rep.Errors, rep.Issues)
	}
	files := map[string]bool{}
	for _, is := range rep.Issues {
		files[is.File] = true
	}
	if !files["config.yaml"] || !files["rules/rules.yaml"] {
		t.Fatalf("两份文件都该出现在报告里，实际 %+v", files)
	}
}

// 数据源地址写错会让 geo 永远下不下来，必须是错误而不是提醒。
func TestRunBadRulesetsURL(t *testing.T) {
	root := healthyRoot(t)
	writeFile(t, root, "rules/rulesets.yaml", `version: 1
refresh_interval: 168h
geosite_url: "ftp://example.com/geosite.dat"
geoip_url: https://example.com/geoip.dat
`)
	rep := Run(filepath.Join(root, "config.yaml"))
	if rep.OK {
		t.Fatal("非 http/https 地址应当报错")
	}
}

// 缺 sources.yaml 只是"没有自动来源"，不该拦住启动。
func TestRunMissingSourcesIsWarn(t *testing.T) {
	root := healthyRoot(t)
	if err := os.Remove(filepath.Join(root, "sources", "sources.yaml")); err != nil {
		t.Fatal(err)
	}
	rep := Run(filepath.Join(root, "config.yaml"))
	if !rep.OK {
		t.Fatalf("缺 sources.yaml 不该算错误：%+v", rep.Issues)
	}
	if rep.Warnings == 0 {
		t.Fatal("应当至少有一条提醒")
	}
}

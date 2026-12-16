package rule

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// TestEngineReloadAppliesNewTargets 覆盖"目标保存后立即生效"：
// Reload 必须换掉快照，新目标马上出现在 Targets() 里，不用重启进程。
func TestEngineReloadAppliesNewTargets(t *testing.T) {
	dir := t.TempDir()
	rulesPath := filepath.Join(dir, "rules.yaml")
	targetsPath := filepath.Join(dir, "targets.yaml")
	setsPath := filepath.Join(dir, "rulesets.yaml")

	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(rulesPath, "version: 1\nrules:\n  - { name: final, match: { type: final }, action: any }\n")
	write(setsPath, "version: 1\n")
	write(targetsPath, `version: 1
targets:
  - name: default
    builtin: true
    url: http://127.0.0.1:1/
    interval: 10m
`)

	e, err := New(Options{
		RulesPath: rulesPath, TargetsPath: targetsPath, RuleSetsPath: setsPath,
		DataDir: dir, Log: slog.Default(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	if _, ok := e.Targets()["extra"]; ok {
		t.Fatal("初始就不该有 extra 目标")
	}

	write(rulesPath, `version: 1
rules:
  - { name: local, match: { type: domain, value: ["example.com"] }, action: direct }
  - { name: final, match: { type: final }, action: any }
`)
	write(targetsPath, `version: 1
targets:
  - name: default
    builtin: true
    url: http://127.0.0.1:1/
    interval: 10m
  - name: extra
    url: http://127.0.0.1:2/
    interval: 1m
`)
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if _, ok := e.Targets()["extra"]; !ok {
		t.Fatal("Reload 后新目标没有生效")
	}
	// local + final：预置规则不再由代码补，文件里有什么就是什么
	if e.RuleCount() != 2 {
		t.Fatalf("规则条数 = %d, 期望 2", e.RuleCount())
	}

	// 写坏文件时 Reload 必须失败且保留旧快照。
	write(targetsPath, "version: 1\ntargets:\n  - name: \"\"\n")
	if err := e.Reload(); err == nil {
		t.Fatal("非法目标文件应当 Reload 失败")
	}
	if _, ok := e.Targets()["extra"]; !ok {
		t.Fatal("Reload 失败后旧快照被破坏了")
	}
}

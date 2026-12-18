package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/FanchangWang/seno/internal/assets"
	"github.com/FanchangWang/seno/internal/rule"
)

// 引导页列出的服务项必须和出厂模板一一对应：模板里加了 target 忘了加到引导页，
// 或者引导页写了模板里没有的名字，都会让用户勾了等于没勾、或者怎么都删不掉。
func TestSetupServicesMatchTemplate(t *testing.T) {
	rawTargets, err := assets.FS.ReadFile("templates/rules/targets.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var tf rule.TargetsFile
	if err := yaml.Unmarshal(rawTargets, &tf); err != nil {
		t.Fatal(err)
	}
	wantOrder := make([]string, 0, len(tf.Targets))
	want := map[string]bool{}
	for _, tg := range tf.Targets {
		if tg.Name == rule.DefaultTarget {
			continue
		}
		wantOrder = append(wantOrder, tg.Name)
		want[tg.Name] = true
	}

	rawRules, err := assets.FS.ReadFile("templates/rules/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var rf rule.RulesFile
	if err := yaml.Unmarshal(rawRules, &rf); err != nil {
		t.Fatal(err)
	}
	hasRule := map[string]bool{}
	for _, r := range rf.Rules {
		if r.Group == rule.GroupTop && !rule.ReservedAction(r.Action) {
			hasRule[r.Action] = true
		}
	}

	got := map[string]bool{}
	gotOrder := make([]string, 0, len(want))
	for _, s := range setupServices() {
		if got[s.Name] {
			t.Errorf("引导页服务项重复：%s", s.Name)
		}
		got[s.Name] = true
		gotOrder = append(gotOrder, s.Name)
		if !want[s.Name] {
			t.Errorf("引导页列出了模板里不存在的目标：%s", s.Name)
		}
		if !hasRule[s.Name] {
			t.Errorf("引导页服务项 %s 在模板里没有配套的先生效规则", s.Name)
		}
	}
	for name := range want {
		if !got[name] {
			t.Errorf("模板里的服务目标 %s 没有出现在引导页", name)
		}
	}
	// 顺序也要和出厂模板一致：引导页、targets.yaml、rules.yaml 三处分组相同，用户不会看糊涂。
	if strings.Join(gotOrder, ",") != strings.Join(wantOrder, ",") {
		t.Errorf("引导页服务顺序 %v 与出厂模板 targets 顺序 %v 不一致", gotOrder, wantOrder)
	}
}

func TestApplySetupTargets(t *testing.T) {
	writeTemplates := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		if _, err := assets.Install(root); err != nil {
			t.Fatal(err)
		}
		return root
	}

	t.Run("只保留勾选的目标与配套规则", func(t *testing.T) {
		root := writeTemplates(t)
		picked := []string{"github", "xage"}
		if err := applySetupTargets(root, setupRequest{Targets: &picked}); err != nil {
			t.Fatal(err)
		}
		tf, err := rule.LoadTargets(filepath.Join(root, "rules", "targets.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, tg := range tf.Targets {
			names[tg.Name] = true
		}
		for _, name := range []string{"default", "github", "xage"} {
			if !names[name] {
				t.Errorf("目标 %s 应保留", name)
			}
		}
		for _, name := range []string{"gemini", "xvideo", "youtube", "telegram", "chatgpt"} {
			if names[name] {
				t.Errorf("目标 %s 未勾选，应删除", name)
			}
		}

		rf, err := rule.LoadRules(filepath.Join(root, "rules", "rules.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		actions := map[string]bool{}
		for _, r := range rf.Rules {
			if !rule.ReservedAction(r.Action) {
				actions[r.Action] = true
			}
		}
		for _, a := range []string{"gemini", "xvideo", "youtube", "telegram", "chatgpt"} {
			if actions[a] {
				t.Errorf("规则动作 %s 的目标已删，规则应一起删除", a)
			}
		}
		// x 规则的 action 是 xage，按 action 匹配才能正确保留它。
		keep := map[string]bool{}
		for _, r := range rf.Rules {
			keep[r.Name] = true
		}
		for _, name := range []string{"private", "private-ip", "github", "x", "cn-site", "non-cn", "final"} {
			if !keep[name] {
				t.Errorf("规则 %s 应保留", name)
			}
		}
		if err := rule.ValidateRulesFile(rf, tf); err != nil {
			t.Errorf("裁剪后的配置没有通过校验：%v", err)
		}
	})

	t.Run("全选不改动模板文件", func(t *testing.T) {
		root := writeTemplates(t)
		tpath := filepath.Join(root, "rules", "targets.yaml")
		before, err := os.ReadFile(tpath)
		if err != nil {
			t.Fatal(err)
		}
		all := make([]string, 0, len(setupServices()))
		for _, s := range setupServices() {
			all = append(all, s.Name)
		}
		if err := applySetupTargets(root, setupRequest{Targets: &all}); err != nil {
			t.Fatal(err)
		}
		after, err := os.ReadFile(tpath)
		if err != nil {
			t.Fatal(err)
		}
		if string(before) != string(after) {
			t.Error("全选时不应重写 targets.yaml")
		}
	})

	t.Run("一个都不勾只留基线与通用规则", func(t *testing.T) {
		root := writeTemplates(t)
		none := []string{}
		if err := applySetupTargets(root, setupRequest{Targets: &none}); err != nil {
			t.Fatal(err)
		}
		tf, err := rule.LoadTargets(filepath.Join(root, "rules", "targets.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if len(tf.Targets) != 1 || tf.Targets[0].Name != rule.DefaultTarget {
			t.Fatalf("应只剩 default，实际 %d 个目标", len(tf.Targets))
		}
		rf, err := rule.LoadRules(filepath.Join(root, "rules", "rules.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if err := rule.ValidateRulesFile(rf, tf); err != nil {
			t.Errorf("裁到只剩基线后校验失败：%v", err)
		}
	})

	t.Run("未传 targets 时保留全部出厂目标", func(t *testing.T) {
		root := writeTemplates(t)
		if err := applySetupTargets(root, setupRequest{}); err != nil {
			t.Fatal(err)
		}
		tf, err := rule.LoadTargets(filepath.Join(root, "rules", "targets.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if len(tf.Targets) != 1+len(setupServices()) {
			t.Errorf("应保留 default 与全部服务目标，实际 %d 个", len(tf.Targets))
		}
	})
}

package rule

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func m(t, v string, resolve bool) *Match {
	return &Match{Type: t, Value: []string{v}, Resolve: boolPtr(resolve)}
}

// 空文件（一条规则都没有）要铺上出厂预置：系统规则带路、预置基线在后、final 收尾。
func TestEnsureDefaultsOnlyWhenEmpty(t *testing.T) {
	f := &RulesFile{}
	if !f.EnsureDefaults() {
		t.Fatal("空规则集应当铺出厂预置")
	}

	want := []string{"private", "private-ip",
		"apple-cn", "google-cn", "microsoft-cn", "games-cn", "cn-site", "non-cn", "cn-ip", "final"}
	if got := names(f.Rules); !reflect.DeepEqual(got, want) {
		t.Fatalf("出厂预置顺序不对：%v", got)
	}

	// 预置规则全部落在「后生效」，不带任何锁定标记
	for _, r := range f.Rules {
		if r.IsSystem() || r.IsFinal() {
			continue
		}
		if r.Group != GroupBottom {
			t.Fatalf("%s 的分组是 %q，期望后生效", r.Name, r.Group)
		}
	}

	// 已经非空时不再补：否则用户删掉的预置规则会在下次启动复活
	if f.EnsureDefaults() {
		t.Fatal("非空规则集不该被 EnsureDefaults 改动")
	}
}

// 删掉一条预置规则后再读盘，它不应该被补回来。
func TestDeletedDefaultRuleStaysDeleted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rules.yaml")
	src := `version: 1
rules:
  - { name: private, match: { type: geosite, value: private }, action: direct }
  - { name: private-ip, match: { type: geoip, value: private }, action: direct }
  - { name: cn-ip, match: { type: geoip, value: cn, resolve: true }, action: direct }
  - { name: final, match: { type: final }, action: proxy }
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := LoadRules(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(f.Rules); !reflect.DeepEqual(got, []string{"private", "private-ip", "cn-ip", "final"}) {
		t.Fatalf("加载时不该补回被删的预置规则：%v", got)
	}
}

// 预置规则可以被改匹配值/动作、改名、挪到「先生效」——它们就是普通规则。
func TestDefaultRuleIsEditable(t *testing.T) {
	f := &RulesFile{}
	f.EnsureDefaults()
	for i := range f.Rules {
		if f.Rules[i].Name != "cn-site" {
			continue
		}
		f.Rules[i].Name = "cn-web"
		f.Rules[i].Match = m("geosite", "cn", false)
		f.Rules[i].Action = ActionProxy
		f.Rules[i].Group = GroupTop
	}
	f.Normalize()

	if f.Rules[2].Name != "cn-web" || f.Rules[2].Group != GroupTop || f.Rules[2].Action != ActionProxy {
		t.Fatalf("预置规则应当可改可挪：%+v", f.Rules[2])
	}
}

func names(rs []Rule) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Name
	}
	return out
}

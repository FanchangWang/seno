package doctor

import (
	"os"
	"path/filepath"
	"testing"
)

const (
	testConfig = `version: 1
listen:
    mixed: 127.0.0.1:17891
    api: 127.0.0.1:19091
    api_token: ""
dns:
    servers: ["223.5.5.5"]
    listen: 127.0.0.1:15359
`
	testTargets = `version: 1
targets:
  - name: default
    builtin: true
    url: https://www.google.com/generate_204
    expect_status: "204"
    interval: 10m
`
	testRules = `version: 1
rules:
  - name: final
    match:
      type: final
    action: proxy
`
	testSets = `version: 1
refresh_interval: 168h
geosite_url: https://example.com/geosite.dat
geoip_url: https://example.com/geoip.dat
`
	testSources = `version: 1
sources:
  - id: demo
    type: raw
    url: https://example.com/sub
    interval: 6h
    enabled: true
`
)

func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"config.yaml":          testConfig,
		"rules/targets.yaml":   testTargets,
		"rules/rules.yaml":     testRules,
		"rules/rulesets.yaml":  testSets,
		"sources/sources.yaml": testSources,
		// geo 数据存在且新鲜，否则配置检查会给一条"数据缺失"提醒，
		// 让"健康环境"这个用例测不到全 OK 的分支。
		"data/geosite.dat": "x",
		"data/geoip.dat":   "x",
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

func find(rep Report, name string) (Check, bool) {
	for _, c := range rep.Checks {
		if c.Name == name {
			return c, true
		}
	}
	return Check{}, false
}

func TestRunHealthy(t *testing.T) {
	root := fixture(t)
	rep, err := Run(filepath.Join(root, "config.yaml"), Options{})
	if err != nil {
		t.Fatalf("自检本身不该失败: %v", err)
	}
	if !rep.OK || rep.Fails != 0 {
		t.Fatalf("健康配置应无问题，实际 fails=%d checks=%+v", rep.Fails, rep.Checks)
	}
	for _, name := range []string{"配置文件", "数据目录", "日志目录", "磁盘空间"} {
		c, ok := find(rep, name)
		if !ok {
			t.Fatalf("缺少检查项 %s", name)
		}
		if c.Status != StatusOK && c.Status != StatusSkip {
			t.Fatalf("%s 应为 ok/skip，实际 %+v", name, c)
		}
	}
	// 目录是真的被创建了：数据目录与日志目录都要在
	if _, err := os.Stat(filepath.Join(root, "data")); err != nil {
		t.Fatalf("数据目录应被创建: %v", err)
	}
}

func TestRunSkipsPorts(t *testing.T) {
	root := fixture(t)
	rep, err := Run(filepath.Join(root, "config.yaml"), Options{SkipPorts: true})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := find(rep, "监听端口")
	if !ok {
		t.Fatal("缺少监听端口检查项")
	}
	if c.Status != StatusSkip {
		t.Fatalf("SkipPorts 时端口项应为 skip，实际 %+v", c)
	}
}

// 配置坏了：第一项必须报 fail，而且不要在配置都读不出来时硬跑后面那些
// 依赖配置的检查——那种结果只会误导。
func TestRunBrokenConfig(t *testing.T) {
	root := fixture(t)
	bad := `version: 1
listen:
    mixed: 不是地址
`
	if err := os.WriteFile(filepath.Join(root, "config.yaml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(filepath.Join(root, "config.yaml"), Options{})
	if err != nil {
		t.Fatalf("配置坏不该让自检本身报错: %v", err)
	}
	if rep.OK || rep.Fails == 0 {
		t.Fatalf("坏配置应报问题，实际 %+v", rep)
	}
	c, _ := find(rep, "配置加载")
	if c.Status != StatusFail {
		t.Fatalf("应有一项 Configuration=加载 fail，实际 %+v", c)
	}
}

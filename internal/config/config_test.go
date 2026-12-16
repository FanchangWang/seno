package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func writeTemp(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadKeepsDefaultsForOmittedFields(t *testing.T) {
	p := writeTemp(t, "version: 1\nlog:\n  level: debug\n")
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Log.Level != "debug" {
		t.Fatalf("level = %q", cfg.Log.Level)
	}
	if cfg.Listen.Mixed != "0.0.0.0:7890" {
		t.Fatalf("mixed 默认值丢失: %q", cfg.Listen.Mixed)
	}
	if cfg.Probe.MaxBytes != 5<<20 {
		t.Fatalf("max_bytes 默认值丢失: %d", cfg.Probe.MaxBytes)
	}
	if cfg.Probe.DefaultInterval.Std() != 10*time.Minute {
		t.Fatalf("interval 解析错误: %v", cfg.Probe.DefaultInterval.Std())
	}
}

// 未知字段与写错的键名必须报错：静默忽略会让进程带着默认值跑起来，
// 表现为"保存成功了但配置没生效"，最难排查。
func TestParseRejectsUnknownField(t *testing.T) {
	if _, err := Parse([]byte("version: 1\nlisten:\n  mixd: 127.0.0.1:7890\n")); err == nil {
		t.Fatal("期望未知字段报错")
	}
	if _, err := Parse([]byte("a: 1\n")); err == nil {
		t.Fatal("期望无关字段报错")
	}
}

func TestLoadRejectsInvalid(t *testing.T) {
	cases := map[string]string{
		"版本":      "version: 2\n",
		"重复字段类型":  "version: 1\nprobe:\n  concurrency: 0\n",
		"坏 CIDR":  "version: 1\ndns:\n  fake_ip_range: \"198.18.0.0/40\"\n",
		"坏时长":     "version: 1\nprobe:\n  timeout: \"30\"\n",
		"DNS 用域名": "version: 1\ndns:\n  servers: [\"https://dns.alidns.com/dns-query\"]\n",
		"日志文件数":   "version: 1\nlog:\n  max_files: 0\n",
	}
	for name, body := range cases {
		if _, err := Load(writeTemp(t, body)); err == nil {
			t.Errorf("%s: 期望报错，实际通过", name)
		}
	}
}

func TestLoadAllowsTokenOnPublicListener(t *testing.T) {
	p := writeTemp(t, "version: 1\nlisten:\n  api: \"0.0.0.0:9090\"\n  api_token: \"abc\"\n")
	if _, err := Load(p); err != nil {
		t.Fatal(err)
	}
}

// 局域网自用不设 token 是允许的：启动时只 WARN，公网来源由 API 层按来路拒绝。
func TestLoadAllowsPublicListenerWithoutToken(t *testing.T) {
	p := writeTemp(t, "version: 1\nlisten:\n  api: \"0.0.0.0:9090\"\n")
	if _, err := Load(p); err != nil {
		t.Fatalf("非回环无 token 不应报错: %v", err)
	}
}

// TestMarshalRoundTrip 保证 Web 引导写出的配置能被 Load 原样读回。
// Duration 若按纳秒整数序列化，Load 会因为缺少单位而失败。
func TestMarshalRoundTrip(t *testing.T) {
	cfg := Default()
	data, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := writeTemp(t, string(data))
	got, err := Load(p)
	if err != nil {
		t.Fatalf("回读失败: %v\n%s", err, data)
	}
	if got.Probe.DefaultInterval != cfg.Probe.DefaultInterval {
		t.Fatalf("probe.default_interval = %v, want %v", got.Probe.DefaultInterval, cfg.Probe.DefaultInterval)
	}
	if got.DNS.Timeout != cfg.DNS.Timeout {
		t.Fatalf("dns.timeout = %v, want %v", got.DNS.Timeout, cfg.DNS.Timeout)
	}
	if got.Log.Dir != cfg.Log.Dir || got.Storage.Path != cfg.Storage.Path {
		t.Fatalf("路径字段丢失: %+v %+v", got.Log, got.Storage)
	}
	// 写出来的时长要像人手写的那样简短。
	if s := string(data); strings.Contains(s, "10m0s") || strings.Contains(s, "h0m0s") {
		t.Fatalf("时长格式未化简:\n%s", s)
	}
}

func TestDurationMarshalTidy(t *testing.T) {
	cases := map[Duration]string{
		Duration(10 * time.Minute):       "10m",
		Duration(time.Hour):              "1h",
		Duration(90 * time.Second):       "1m30s",
		Duration(500 * time.Millisecond): "500ms",
		Duration(3 * time.Second):        "3s",
	}
	for in, want := range cases {
		v, err := in.MarshalYAML()
		if err != nil {
			t.Fatal(err)
		}
		if v != want {
			t.Fatalf("%v → %v, want %q", in.Std(), v, want)
		}
	}
}

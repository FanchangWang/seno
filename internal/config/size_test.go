package config

import (
	"encoding/json"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestParseByteSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"", 0},
		{"0", 0},
		{"512", 512},
		{"512b", 512},
		{"512B", 512},
		{"8k", 8 << 10},
		{"8kb", 8 << 10},
		{"4m", 4 << 20},
		{"4MB", 4 << 20},
		{"4mib", 4 << 20},
		{"1g", 1 << 30},
		{"1.5m", 1572864},
		{" 2 MB ", 2 << 20},
		{"4194304", 4194304},
		{"-1", -1},
	}
	for _, c := range cases {
		got, err := parseByteSize(c.in)
		if err != nil {
			t.Fatalf("%q 解析失败: %v", c.in, err)
		}
		if int64(got) != c.want {
			t.Fatalf("%q = %d, 期望 %d", c.in, int64(got), c.want)
		}
	}
	for _, bad := range []string{"abc", "m", "4x", "4m5"} {
		if _, err := parseByteSize(bad); err == nil {
			t.Fatalf("%q 应该报错", bad)
		}
	}
}

func TestByteSizeString(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0"},
		{1024, "1KB"},
		{4194304, "4MB"},
		{5 << 20, "5MB"},
		{1 << 30, "1GB"},
		{1536, "1536"}, // 不是 1KB 的整倍数，退回裸字节
		{2097152, "2MB"},
	}
	for _, c := range cases {
		if got := ByteSize(c.in).String(); got != c.want {
			t.Fatalf("%d → %q, 期望 %q", c.in, got, c.want)
		}
	}
}

func TestByteSizeYAML(t *testing.T) {
	var f struct {
		A ByteSize `yaml:"a"`
		B ByteSize `yaml:"b"`
		C ByteSize `yaml:"c"`
	}
	if err := yaml.Unmarshal([]byte("a: 4194304\nb: 4MB\nc: 1.5m\n"), &f); err != nil {
		t.Fatal(err)
	}
	if f.A != 4194304 || f.B != 4<<20 || f.C != 1572864 {
		t.Fatalf("解析结果不对: %+v", f)
	}
	out, err := yaml.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	// 1.5MB = 1572864 = 1536KB，是整 KB 就按 KB 输出（不回退成裸字节，也不丢精度）。
	want := "a: 4MB\nb: 4MB\nc: 1536KB\n"
	if string(out) != want {
		t.Fatalf("写回 YAML = %q, 期望 %q", string(out), want)
	}
}

func TestByteSizeJSON(t *testing.T) {
	var f struct {
		A ByteSize `json:"a"`
	}
	if err := json.Unmarshal([]byte(`{"a":"8MB"}`), &f); err != nil {
		t.Fatal(err)
	}
	if f.A != 8<<20 {
		t.Fatalf("字符串形式解析错: %d", f.A)
	}
	if err := json.Unmarshal([]byte(`{"a":2097152}`), &f); err != nil {
		t.Fatal(err)
	}
	if f.A != 2<<20 {
		t.Fatalf("数字形式解析错: %d", f.A)
	}
	out, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `{"a":"2MB"}` {
		t.Fatalf("JSON 输出 = %s", out)
	}
}

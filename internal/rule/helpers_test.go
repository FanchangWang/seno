package rule

import (
	"net/netip"
	"testing"

	"gopkg.in/yaml.v3"
)

func mustAddr(t *testing.T, s string) netip.Addr {
	t.Helper()
	a, err := netip.ParseAddr(s)
	if err != nil {
		t.Fatalf("ParseAddr(%q): %v", s, err)
	}
	return a
}

// scalarOrSeq 把 YAML 片段解析成节点，供 UnmarshalYAML 单测直接使用。
func scalarOrSeq(t *testing.T, raw string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("yaml: %v", err)
	}
	if len(doc.Content) == 0 {
		t.Fatalf("空 YAML")
	}
	return doc.Content[0]
}

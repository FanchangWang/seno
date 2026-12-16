package collector

import (
	"os"
	"path/filepath"
	"testing"
)

// ipupdate 的 ipp/ 布局：<dialect>/<编号>/config.*，目录本身没有配置文件。
// WalkDir 必须能下钻这一层，否则从 ipp 采到 0 个节点。
func TestWalkDirNumberedSubdirs(t *testing.T) {
	root := t.TempDir()
	hy2 := filepath.Join(root, "hysteria2", "1")
	if err := os.MkdirAll(hy2, 0o755); err != nil {
		t.Fatal(err)
	}
	hy2json := `{"server":"[2001:bc8:32d7:17b::4]:22000","auth":"pw","tls":{"sni":"www.microsoft.com","insecure":true}}`
	if err := os.WriteFile(filepath.Join(hy2, "config.json"), []byte(hy2json), 0o644); err != nil {
		t.Fatal(err)
	}

	clash := filepath.Join(root, "clash.meta2", "2")
	if err := os.MkdirAll(clash, 0o755); err != nil {
		t.Fatal(err)
	}
	clashYAML := `proxies:
  - {name: a, type: ss, server: 1.2.3.4, port: 443, cipher: aes-256-gcm, password: p}
`
	if err := os.WriteFile(filepath.Join(clash, "config.yaml"), []byte(clashYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	res := WalkDir(root, []string{"hysteria2", "clash.meta2"}, "t")
	if len(res.Nodes) != 2 {
		t.Fatalf("节点数=%d，期望 2（%v）", len(res.Nodes), res.Errors)
	}
}

// 直接放在 dialect 目录下的配置仍按原方式解析，不受下钻逻辑影响。
func TestWalkDirFlatDialect(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "clash.meta")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `proxies:
  - {name: a, type: ss, server: 1.2.3.4, port: 443, cipher: aes-256-gcm, password: p}
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	res := WalkDir(root, []string{"clash.meta"}, "t")
	if len(res.Nodes) != 1 {
		t.Fatalf("节点数=%d，期望 1", len(res.Nodes))
	}
}

// 不填 dialects（面板新建订阅就是这种情况）不能一个目录都不进：
// 空表必须按 DefaultDialects 全采，否则表现为"拉取成功但解析出 0 个节点"。
func TestWalkDirEmptyDialectsMeansAll(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "clash.meta2", "1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `proxies:
  - {name: a, type: ss, server: 1.2.3.4, port: 443, cipher: aes-256-gcm, password: p}
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	res := WalkDir(root, nil, "t")
	if len(res.Nodes) != 1 {
		t.Fatalf("空 dialects 应全采，节点数=%d（%v）", len(res.Nodes), res.Errors)
	}
}

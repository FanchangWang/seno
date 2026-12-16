package source

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// raw 来源必须能吃下 Clash/mihomo 配置（proxies 列表），
// 不能只认 URI 列表，否则订阅 mihomo 配置一律「解析出 0 个节点」。
func TestFetchRawClashYAML(t *testing.T) {
	const body = `proxies:
  - name: ss-a
    type: ss
    server: 1.2.3.4
    port: 443
    cipher: aes-256-gcm
    password: pw
  - name: hy2-b
    type: hysteria2
    server: 5.6.7.8
    port: 22000
    password: pw
    sni: www.microsoft.com
`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	res, err := Fetch(context.Background(), Source{ID: "t", Type: "raw", URL: srv.URL}, t.TempDir(), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Nodes) != 2 {
		t.Fatalf("节点数=%d，期望 2", len(res.Nodes))
	}
}

// 纯 URI 列表仍要能走通。
func TestFetchRawURIText(t *testing.T) {
	const body = "ss://YWVzLTI1Ni1nY206cHc@1.2.3.4:443#a\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	res, err := Fetch(context.Background(), Source{ID: "t", Type: "raw", URL: srv.URL}, t.TempDir(), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Nodes) != 1 {
		t.Fatalf("节点数=%d，期望 1", len(res.Nodes))
	}
}

// archive 指定 path 时只采该子目录：仓库根目录的历史归档不应混进节点池。
func TestFetchArchiveWithPath(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string]string{
		"repo-master/clash.meta/1/config.yaml": `proxies:
  - {name: old, type: ss, server: 9.9.9.9, port: 443, cipher: aes-256-gcm, password: p}
`,
		"repo-master/backup/img/1/2/ipp/clash.meta2/1/config.yaml": `proxies:
  - {name: live, type: ss, server: 1.2.3.4, port: 8443, cipher: aes-256-gcm, password: p}
`,
	}
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()

	res, err := Fetch(context.Background(), Source{
		ID: "t", Type: "archive", URL: srv.URL,
		Path:     "backup/img/1/2/ipp",
		Dialects: []string{"clash.meta2", "clash.meta"},
	}, t.TempDir(), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Nodes) != 1 || res.Nodes[0].Port != 8443 {
		t.Fatalf("应只采 ipp 子目录，得到 %d 个节点: %+v", len(res.Nodes), res.Nodes)
	}
}

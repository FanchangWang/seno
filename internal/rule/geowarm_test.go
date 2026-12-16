package rule

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 测速要能识别"能用但慢"和"根本不能用"，并把可用的按速度排前面。
func TestProbeSourcesRanksFastFirst(t *testing.T) {
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, probeBytes))
	}))
	defer fast.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer broken.Close()

	probes := probeSources(context.Background(), "https://github.com/x/y", []string{broken.URL, fast.URL}, 3*time.Second)
	if len(probes) != 2 {
		t.Fatalf("应有两个测速结果，实际 %d", len(probes))
	}
	if probes[0].Prefix != fast.URL {
		t.Fatalf("可用源应排第一：%+v", probes)
	}
	if probes[0].KBps <= 0 || probes[0].Bytes < probeFloor {
		t.Fatalf("可用源的速度统计不对：%+v", probes[0])
	}
	if probes[1].Err == "" {
		t.Fatalf("404 的源应判为不可用：%+v", probes[1])
	}
}

// 最快的源下载失败时，要自动退到下一个能用的源，而不是直接放弃。
func TestWarmGeoFallsBackWhenDownloadFails(t *testing.T) {
	payload := make([]byte, 64<<10)
	for i := range payload {
		payload[i] = byte(i)
	}
	// 测速（带 Range）立刻成功，正式下载（无 Range）直接 403：
	// 它会被排到最前面，从而逼着代码走"失败换下一个源"这条路。
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			_, _ = w.Write(make([]byte, probeBytes))
			return
		}
		http.Error(w, "denied", http.StatusForbidden)
	}))
	defer flaky.Close()
	// 测速阶段特意慢一点，保证 flaky 排第一。
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			time.Sleep(300 * time.Millisecond)
		}
		_, _ = w.Write(payload)
	}))
	defer slow.Close()

	old := PrewarmMirrors
	PrewarmMirrors = []string{flaky.URL, slow.URL}
	defer func() { PrewarmMirrors = old }()

	dir := t.TempDir()
	rs := &RuleSets{GeoIPURL: "https://github.com/a/geoip.dat", GeositeURL: "https://github.com/a/geosite.dat"}
	res := WarmGeo(context.Background(), dir, rs, nil)
	if res.Err != nil {
		t.Fatalf("应回退到可用源，实际失败：%v", res.Err)
	}
	if res.Prefix != slow.URL {
		t.Fatalf("应选中能下载的源：%+v", res)
	}
	if n := len(MissingGeoData(dir)); n != 0 {
		t.Fatalf("两个数据文件都该落地，仍缺 %d 个", n)
	}
	for _, name := range []string{GeoFileIP, GeoFileSite} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("读取 %s: %v", name, err)
		}
		if len(b) != len(payload) {
			t.Fatalf("%s 大小不对：%d", name, len(b))
		}
	}
}

// 地址不是 GitHub 时，加速前缀不生效，只该留直连（否则等于同一地址测多遍）。
func TestUsableMirrorsSkipsIneffectivePrefix(t *testing.T) {
	old := PrewarmMirrors
	PrewarmMirrors = []string{"", "https://gh-proxy.com", "https://ghfast.top"}
	defer func() { PrewarmMirrors = old }()

	if got := usableMirrors("https://github.com/a/geoip.dat"); len(got) != 3 {
		t.Fatalf("GitHub 地址应保留全部源：%v", got)
	}
	got := usableMirrors("https://cdn.example.com/geoip.dat")
	if len(got) != 1 || got[0] != "" {
		t.Fatalf("非 GitHub 地址应只留直连：%v", got)
	}
}

// 数据already齐了就不该再打任何网络请求。
func TestWarmGeoSkipsWhenDataReady(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{GeoFileIP, GeoFileSite} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res := WarmGeo(context.Background(), dir, nil, nil)
	if res.Err != nil || len(res.Files) != 0 || len(res.Probes) != 0 {
		t.Fatalf("数据齐了不该再下载：%+v", res)
	}
}

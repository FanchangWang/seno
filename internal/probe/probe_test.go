package probe

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FanchangWang/seno/internal/rule"
)

func TestRegionAllowed(t *testing.T) {
	allow := []string{"us", "JP", " hk "}
	cases := map[string]bool{"US": true, "jp": true, "HK": true, "CN": false, "": false}
	for loc, want := range cases {
		if got := regionAllowed(allow, loc); got != want {
			t.Fatalf("regionAllowed(%q) = %v, want %v", loc, got, want)
		}
	}
}

func TestExitRegionParsesLoc(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "fl=1f2\nh=www.cloudflare.com\nip=203.0.113.9\nts=1700000000\nloc=hk\n")
	}))
	defer srv.Close()
	loc, _, err := exitRegion(context.Background(), &http.Transport{}, srv.URL, 5*time.Second)
	if err != nil {
		t.Fatalf("exitRegion 报错: %v", err)
	}
	if loc != "HK" {
		t.Fatalf("loc = %q, want HK", loc)
	}
}

func TestExitRegionMissingLoc(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hello")
	}))
	defer srv.Close()
	if _, _, err := exitRegion(context.Background(), &http.Transport{}, srv.URL, 5*time.Second); err == nil {
		t.Fatal("没有 loc= 时应返回错误")
	}
}

func TestGeminiNameToCode(t *testing.T) {
	cases := map[string]string{"Hong Kong": "HK", " Japan ": "JP", "South Korea": "KR", "Atlantis": "ATLANTIS"}
	for name, want := range cases {
		if got := geminiNameToCode(name); got != want {
			t.Fatalf("geminiNameToCode(%q) = %q, want %q", name, got, want)
		}
	}
}

// 目标判定在阶段六变成"通用检查链"：正文命中/缺失都靠一条 body check 表达，
// 不再有 age_check 这种专属开关。
func TestProbeOneBodyChecks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Language") != "en-US,en;q=0.9" {
			t.Errorf("Accept-Language = %q", r.Header.Get("Accept-Language"))
		}
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `<html><body>normal tweet wataa</body></html>`)
	}))
	defer srv.Close()

	// 正向：正文含特征串 → 通过。
	ok := &rule.Target{Checks: []rule.Check{{Type: rule.CheckBody, Value: "wataa"}}}
	if res := probeOne(context.Background(), &http.Transport{}, ok, srv.URL, 5*time.Second); !res.Pass() {
		t.Fatalf("应通过：%s %s", res.Status, res.Err)
	}

	// 正向缺失 → CONTENT_BLOCKED，并带自定义文案。
	miss := &rule.Target{Checks: []rule.Check{{Type: rule.CheckBody, Value: "wataa2", Label: "正文不对"}}}
	res := probeOne(context.Background(), &http.Transport{}, miss, srv.URL, 5*time.Second)
	if res.Status != ContentBlocked || res.Err != "正文不对" {
		t.Fatalf("应判 CONTENT_BLOCKED/正文不对，得到 %s/%q", res.Status, res.Err)
	}

	// 排除式：出现就失败（年龄墙、地区落地页都这么写）。
	bad := &rule.Target{Checks: []rule.Check{{Type: rule.CheckBody, Value: "wataa", Not: true, Label: "命中年龄墙"}}}
	res = probeOne(context.Background(), &http.Transport{}, bad, srv.URL, 5*time.Second)
	if res.Status != ContentBlocked || res.Err != "命中年龄墙" {
		t.Fatalf("排除式应失败，得到 %s/%q", res.Status, res.Err)
	}

	// 状态码不符 → STATUS_MISMATCH，即使正文特征出现也不放行。
	code := &rule.Target{
		ExpectStatus: rule.StatusSpec{Codes: []int{204}},
		Checks:       []rule.Check{{Type: rule.CheckBody, Value: "wataa"}},
	}
	if res := probeOne(context.Background(), &http.Transport{}, code, srv.URL, 5*time.Second); res.Status != StatusMismatch {
		t.Fatalf("应判 STATUS_MISMATCH，得到 %s", res.Status)
	}
}

// expectOf：checks 里显式的 status 覆盖顶层 expect_status。
func TestExpectOf(t *testing.T) {
	tg := &rule.Target{
		ExpectStatus: rule.StatusSpec{Any2xx: true},
		Checks:       []rule.Check{{Type: rule.CheckStatus, Value: "204"}},
	}
	if got := expectOf(tg); len(got.Codes) != 1 || got.Codes[0] != 204 {
		t.Fatalf("expectOf = %+v", got)
	}
	plain := &rule.Target{ExpectStatus: rule.StatusSpec{Any2xx: true}}
	if got := expectOf(plain); !got.Any2xx {
		t.Fatalf("expectOf 应回落顶层，得到 %+v", got)
	}
}

// headers 的 @file: 引用仍然有效（cookie 放单独文件，不进 YAML）。
func TestApplyTargetHeadersFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "cookie")
	os.WriteFile(f, []byte("auth_token=abc\n"), 0o600)
	tg := &rule.Target{Headers: map[string]string{
		"Cookie": "@file:" + f,
		"X-Test": "v",
	}}
	req, _ := http.NewRequest(http.MethodGet, "https://x.com/", nil)
	applyTargetHeaders(req, tg)
	if got := req.Header.Get("Cookie"); got != "auth_token=abc" {
		t.Fatalf("Cookie = %q", got)
	}
	if got := req.Header.Get("X-Test"); got != "v" {
		t.Fatalf("X-Test = %q", got)
	}
}

// Endpoints：主端点在前，fallback 依次在后，空串被丢弃。
func TestTargetEndpoints(t *testing.T) {
	tg := &rule.Target{URL: "https://a", Fallback: []string{"https://b", "", " "}}
	got := tg.Endpoints()
	if len(got) != 2 || got[0] != "https://a" || got[1] != "https://b" {
		t.Fatalf("Endpoints = %v", got)
	}
}

package fetchx

import "testing"

func TestNewNormalizes(t *testing.T) {
	cases := map[string]string{
		"https://gh-proxy.com/":  "https://gh-proxy.com",
		" https://gh-proxy.com ": "https://gh-proxy.com",
		"http://127.0.0.1:8080/": "http://127.0.0.1:8080",
	}
	for in, want := range cases {
		if got := New(in).Prefix(); got != want {
			t.Fatalf("New(%q).Prefix()=%q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"", "   ", "gh-proxy.com", "ftp://x.y/z"} {
		if m := New(bad); m != nil {
			t.Fatalf("New(%q) 应为 nil，得到 %q", bad, m.Prefix())
		}
	}
}

func TestRewriteOnlyGitHub(t *testing.T) {
	m := New("https://gh-proxy.com")
	gh := []string{
		"https://raw.githubusercontent.com/a/b/c.txt",
		"https://github.com/golang/go/releases/download/go1.25.0/go1.25.0.linux-armv6l.tar.gz",
		"https://api.github.com/repos/a/b",
		"https://objects.githubusercontent.com/x",
		"https://codeload.github.com/a/b/zip",
	}
	for _, u := range gh {
		want := "https://gh-proxy.com/" + u
		if got := m.Rewrite(u); got != want {
			t.Fatalf("Rewrite(%q)=%q, want %q", u, got, want)
		}
	}
	other := []string{
		"https://gitlab.com/free9999/ipupdate/-/archive/master/x.zip",
		"https://example.com/github.com",
		"https://evilgithub.com/x",
		"ftp://github.com/x",
		"",
	}
	for _, u := range other {
		if got := m.Rewrite(u); got != u {
			t.Fatalf("Rewrite(%q) 不应改写，得到 %q", u, got)
		}
	}
}

func TestRewriteIdempotent(t *testing.T) {
	m := New("https://gh-proxy.com/")
	once := m.Rewrite("https://raw.githubusercontent.com/a/b.txt")
	if twice := m.Rewrite(once); twice != once {
		t.Fatalf("二次改写不应变化：%q → %q", once, twice)
	}
}

func TestRewriteAll(t *testing.T) {
	m := New("https://mirror.example")
	if got := m.RewriteAll("https://gitlab.com/a.zip"); got != "https://mirror.example/https://gitlab.com/a.zip" {
		t.Fatalf("RewriteAll 结果异常: %q", got)
	}
	if got := m.RewriteAll("not-a-url"); got != "not-a-url" {
		t.Fatalf("非 URL 不应改写: %q", got)
	}
}

func TestNilMirror(t *testing.T) {
	var m *Mirror
	u := "https://raw.githubusercontent.com/a/b.txt"
	if got := m.Rewrite(u); got != u {
		t.Fatalf("nil Mirror 不应改写，得到 %q", got)
	}
	if m.Prefix() != "" {
		t.Fatalf("nil Mirror 前缀应为空")
	}
}

func TestDefault(t *testing.T) {
	SetDefault("https://gh-proxy.com")
	if got := Rewrite("https://github.com/a/b"); got != "https://gh-proxy.com/https://github.com/a/b" {
		t.Fatalf("默认镜像未生效: %q", got)
	}
	SetDefault("")
	if got := Rewrite("https://github.com/a/b"); got != "https://github.com/a/b" {
		t.Fatalf("关闭后不应改写: %q", got)
	}
}

func TestIsGitHubHost(t *testing.T) {
	yes := []string{"github.com", "GitHub.com", "raw.githubusercontent.com", "api.github.com", "gist.github.com"}
	no := []string{"notgithub.com", "github.com.evil.tld", "example.com", "gitlab.com"}
	for _, h := range yes {
		if !IsGitHubHost(h) {
			t.Fatalf("%q 应判定为 GitHub", h)
		}
	}
	for _, h := range no {
		if IsGitHubHost(h) {
			t.Fatalf("%q 不应判定为 GitHub", h)
		}
	}
}

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 来源判定只看 TCP 对端地址：本机、局域网、公网三档，别的都按最严处理。
func TestClassify(t *testing.T) {
	cases := map[string]reqSource{
		"127.0.0.1:5000":          srcLocal,
		"[::1]:5000":              srcLocal,
		"[::ffff:127.0.0.1]:5000": srcLocal,
		"192.168.1.9:5000":        srcLAN,
		"10.0.0.7:5000":           srcLAN,
		"172.16.5.4:5000":         srcLAN,
		"100.64.1.2:5000":         srcLAN,
		"169.254.3.3:5000":        srcLAN,
		"[fd12:3456::1]:5000":     srcLAN,
		"[fe80::1]:5000":          srcLAN,
		"1.2.3.4:5000":            srcWAN,
		"[2408:8207::1]:5000":     srcWAN,
		"garbage":                 srcWAN,
	}
	for addr, want := range cases {
		if got := classify(addr); got != want {
			t.Errorf("classify(%q) = %v, 期望 %v", addr, got, want)
		}
	}
}

func newAuthServer(token string) *Server {
	return New(Deps{Token: token, APIListen: "0.0.0.0:9090"})
}

func authCode(s *Server, remote, token string) int {
	r := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	r.RemoteAddr = remote
	// 面板的合法打开方式是 IP（或 localhost），这里统一按 IP 来。
	r.Host = "127.0.0.1:9090"
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	code, _ := s.checkToken(r)
	return code
}

func TestCheckTokenTiers(t *testing.T) {
	// 没配 token：本机与局域网放行，公网拒绝。
	open := newAuthServer("")
	if c := authCode(open, "127.0.0.1:1000", ""); c != 0 {
		t.Errorf("本机应放行, got %d", c)
	}
	if c := authCode(open, "192.168.1.9:1000", ""); c != 0 {
		t.Errorf("局域网应放行, got %d", c)
	}
	if c := authCode(open, "1.2.3.4:1000", ""); c != http.StatusForbidden {
		t.Errorf("公网应拒绝, got %d", c)
	}

	// 配了 token：本机免填，局域网与公网都要带，带错了同样 401。
	locked := newAuthServer("abc")
	if c := authCode(locked, "127.0.0.1:1000", ""); c != 0 {
		t.Errorf("本机应免 token, got %d", c)
	}
	if c := authCode(locked, "192.168.1.9:1000", ""); c != http.StatusUnauthorized {
		t.Errorf("局域网缺 token 应 401, got %d", c)
	}
	if c := authCode(locked, "1.2.3.4:1000", "bad"); c != http.StatusUnauthorized {
		t.Errorf("公网错 token 应 401, got %d", c)
	}
	if c := authCode(locked, "1.2.3.4:1000", "abc"); c != 0 {
		t.Errorf("公网正确 token 应放行, got %d", c)
	}
}

func TestAuthStateReportsTier(t *testing.T) {
	s := newAuthServer("")
	r := httptest.NewRequest(http.MethodGet, "/api/auth", nil)
	r.RemoteAddr = "192.168.1.9:1000"
	r.Host = "192.168.1.9:9090"
	w := httptest.NewRecorder()
	s.handleAuthState(w, r)

	var st authState
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if !st.Authorized || st.TokenSet || !st.APILAN || st.Source != "lan" {
		t.Fatalf("局域网无 token 状态不对: %+v", st)
	}

	// 公网无 token：前端要能看出"被拦了"而不是"要输 token"。
	r.RemoteAddr = "1.2.3.4:1000"
	r.Host = "1.2.3.4:9090"
	w = httptest.NewRecorder()
	s.handleAuthState(w, r)
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if !st.Blocked || st.Authorized || st.NeedToken {
		t.Fatalf("公网无 token 状态不对: %+v", st)
	}
}

// 用域名打开面板（DNS 重绑定的典型形态）一律不放行，除非带了正确的 Token。
func TestDomainHostRejected(t *testing.T) {
	open := newAuthServer("")
	// 本机来源 + 域名 Host：攻击页把域名解析到 127.0.0.1 时就是这个样子。
	r := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	r.RemoteAddr = "127.0.0.1:1000"
	r.Host = "evil.example.com"
	if c, _ := open.checkToken(r); c != http.StatusForbidden {
		t.Errorf("域名 Host 应拒绝, got %d", c)
	}
	// localhost 与 IP 字面量照旧放行。
	for _, host := range []string{"localhost:9090", "127.0.0.1:9090", "[::1]:9090"} {
		r.Host = host
		r.RemoteAddr = "127.0.0.1:1000"
		if c, _ := open.checkToken(r); c != 0 {
			t.Errorf("Host %s 应放行, got %d", host, c)
		}
	}
	// 反代用域名访问，带了正确 Token 仍然可用。
	locked := newAuthServer("abc")
	r.Host = "panel.example.com"
	r.RemoteAddr = "192.168.1.9:1000"
	r.Header.Set("Authorization", "Bearer abc")
	if c, _ := locked.checkToken(r); c != 0 {
		t.Errorf("域名 Host + 正确 Token 应放行, got %d", c)
	}
}

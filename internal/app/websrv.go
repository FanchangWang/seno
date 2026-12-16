// Web UI 服务：整条生命周期只有这一个 HTTP 服务，跟代理互不相关。
//
// 以前是"引导服务 + 启动进度小服务 + 正式 API"三个东西轮流占同一个端口，
// 换端口那一瞬间还要交接监听，容易出空窗。现在只有这一个服务：
//   - 没配置时它出引导页；
//   - 配置写完、代理还在装配时它出启动进度页；
//   - 正式 API 就绪后它把 /api/ 交给 API（只换 handler，不动监听）；
//   - 面板端口变了就"重启这个服务"，也就是关掉旧监听、绑新端口。
package app

import (
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

type webService struct {
	mu   sync.Mutex
	srv  *http.Server
	ln   net.Listener
	addr string
	cur  http.Handler
	log  *slog.Logger
}

func newWebService() *webService { return &webService{} }

// dispatch 是固定的入口：真正处理请求的 handler 可以中途换掉。
func (w *webService) dispatch() http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		h := w.cur
		w.mu.Unlock()
		if h == nil {
			http.NotFound(rw, r)
			return
		}
		h.ServeHTTP(rw, r)
	})
}

// start 把服务起在 addr 上（或换过去），用于"不是从旧监听上发起"的场景：
// 启动、热改端口。端口绑不上会立刻返回错误，不自动换端口——那是用户自己决定的事。
func (w *webService) start(addr string, h http.Handler) error {
	commit, err := w.prepare(addr, h)
	if err != nil {
		return err
	}
	if commit != nil {
		commit()
	}
	return nil
}

// prepare 预先把服务切到 addr 的准备工作做掉，返回 commit 让调用方在
// "响应已经写出去"之后再真正切换。
//
// 为什么分两步：面板端口常常是在一次 HTTP 请求里改的（引导提交、设置保存），
// 立刻关掉旧监听会把这次响应掐断，浏览器那边就成了"提交失败"。不同端口可以在
// 旧监听继续服务的同时就绑好新端口；只有"同端口换主机"（127.0.0.1 → 0.0.0.0）
// 必须先把旧的放掉，那种情况只能放到 commit 里做。
func (w *webService) prepare(addr string, h http.Handler) (func(), error) {
	w.mu.Lock()
	if w.srv != nil && w.addr == addr {
		w.cur = h
		w.mu.Unlock()
		return nil, nil
	}
	same := w.srv != nil && sameAddrPort(w.addr, addr)
	w.mu.Unlock()

	if same {
		return func() { w.swapHost(addr, h) }, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return func() { w.serve(ln, h) }, nil
}

// serve 把已经绑好的监听接管过来，旧监听延迟关闭。
func (w *webService) serve(ln net.Listener, h http.Handler) {
	srv := newHTTPServer(w.dispatch())
	w.mu.Lock()
	prev := w.srv
	w.srv, w.ln, w.addr, w.cur = srv, ln, ln.Addr().String(), h
	w.mu.Unlock()
	go func() { _ = srv.Serve(ln) }()
	if prev != nil {
		// 延迟关：手上这一单响应可能还在从旧监听往外写。现有请求用 keep-alive
		// 复用同一条连接，关掉之后浏览器会自然新建连接。
		go func() { time.Sleep(500 * time.Millisecond); _ = prev.Close() }()
	}
}

// swapHost 处理"端口没变、只是监听主机变了"：必须先放掉旧监听才能绑新的。
// 绑不上就退回原地址继续服务，别让用户手里连个面板都没有。
func (w *webService) swapHost(addr string, h http.Handler) {
	w.mu.Lock()
	old, oldAddr, oldH := w.srv, w.addr, w.cur
	w.srv, w.ln = nil, nil
	w.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	// Windows 上刚关掉的端口不是立刻可复用，给它一点时间。
	time.Sleep(150 * time.Millisecond)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		w.warn("面板端口切换失败，退回原地址", "want", addr, "back", oldAddr, "err", err)
		if oldAddr != "" {
			if back, e2 := net.Listen("tcp", oldAddr); e2 == nil {
				w.serve(back, oldH)
			}
		}
		return
	}
	w.serve(ln, h)
}

func (w *webService) warn(msg string, args ...any) {
	if w.log != nil {
		w.log.Warn(msg, args...)
	}
}

// newHTTPServer 统一超时设置：面板会被浏览器挂着一堆 keep-alive，
// 不设 IdleTimeout 时空标签页一直占 fd。
func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
}

// setHandler 换处理逻辑但不动监听：正式 API 就绪时用它接管。
func (w *webService) setHandler(h http.Handler) {
	w.mu.Lock()
	w.cur = h
	w.mu.Unlock()
}

// running 表示服务正在监听。
func (w *webService) running() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.srv != nil
}

// Addr 返回当前实际监听地址（0.0.0.0 会变成具体值）。
func (w *webService) Addr() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.addr
}

func (w *webService) stop() {
	w.mu.Lock()
	srv := w.srv
	w.srv, w.ln = nil, nil
	w.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
}

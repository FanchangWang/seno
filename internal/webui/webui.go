// Package webui 提供内嵌的 Web 管理界面（单页应用）。
//
// 前端是零依赖的静态文件，构建时用 go:embed 打进二进制，
// 因此不需要 node、不需要单独的静态服务器。
package webui

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var dist embed.FS

// Handler 返回 SPA 处理器：存在的文件直接返回，其余路径回 index.html。
// 带扩展名的未知路径返回 404——否则资源写错时会静默回一页 HTML，
// 浏览器按 MIME 拒绝，样式或脚本"消失"却看不到报错。
func Handler() http.Handler {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic("webui: " + err.Error())
	}
	files := http.FileServer(http.FS(sub))
	etags := buildETags(sub)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		// 浏览器在没找到 <link rel="icon"> 时会盲猜 /favicon.ico。前端用的是
		// svg 图标，这里直接 302 过去，省得每次访问都在日志里留一条 404。
		if p == "favicon.ico" {
			http.Redirect(w, r, "/favicon.svg", http.StatusFound)
			return
		}
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(sub, p); err != nil {
			if ext := path.Ext(p); ext != "" && ext != ".html" {
				http.NotFound(w, r)
				return
			}
			// 前端使用 hash 路由，未知路径统一回首页。
			r = r.Clone(r.Context())
			r.URL.Path = "/"
			p = "index.html"
		}
		// 静态资源走内容哈希做 ETag：embed 里的文件没有修改时间，
		// FileServer 的 Last-Modified 帮不上忙，没有 ETag 时每次刷新都要
		// 重下 app.js（100KB）+ style.css（30KB）。带上 ETag 后浏览器只拿一个 304。
		// 仍然是 no-cache（不是 no-store）：每次都要问一句，升级二进制后
		// 立刻换成新的，不会拿着旧 JS 打新 API。
		w.Header().Set("Cache-Control", "no-cache")
		if tag, ok := etags[p]; ok {
			w.Header().Set("ETag", tag)
			if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, tag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		files.ServeHTTP(w, r)
	})
}

// buildETags 为每个静态文件算一个内容哈希。dist 只有几个文件，启动时算一次足够。
func buildETags(fsys fs.FS) map[string]string {
	out := map[string]string{}
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(raw)
		out[p] = `"` + hex.EncodeToString(sum[:8]) + `"`
		return nil
	})
	return out
}

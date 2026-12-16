// Package fetchx 统一处理"下载地址改写"。
//
// 国内直连 raw.githubusercontent.com / github.com 经常被重置，项目里所有 GitHub
// 抓取点（节点来源、规则集、手动导入）都通过这里改写一次，而不是各自拼前缀。
package fetchx

import (
	"net/url"
	"strings"
	"sync/atomic"
)

// Mirror 表示一个加速前缀；实际地址是 <prefix>/<原始完整 URL>。
type Mirror struct {
	prefix string
}

// New 归一化前缀。空串或非法地址返回 nil（nil 的 Mirror 方法都是无操作）。
func New(prefix string) *Mirror {
	p := strings.TrimSpace(prefix)
	p = strings.TrimRight(p, "/")
	if p == "" {
		return nil
	}
	u, err := url.Parse(p)
	if err != nil || u.Host == "" {
		return nil
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil
	}
	return &Mirror{prefix: p}
}

// Prefix 返回归一化后的前缀（不带尾斜杠）。
func (m *Mirror) Prefix() string {
	if m == nil {
		return ""
	}
	return m.prefix
}

// Rewrite 只改写 GitHub 相关域名；其他地址、非 http(s)、已经带前缀的地址原样返回。
func (m *Mirror) Rewrite(raw string) string {
	if m == nil || raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return raw
	}
	if strings.HasPrefix(raw, m.prefix+"/") {
		return raw
	}
	if !IsGitHubHost(u.Hostname()) {
		return raw
	}
	return m.prefix + "/" + raw
}

// RewriteAll 对所有 http(s) 地址套前缀，对应 resources.yaml 里 url_prefix 的语义。
func (m *Mirror) RewriteAll(raw string) string {
	if m == nil || raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return raw
	}
	if strings.HasPrefix(raw, m.prefix+"/") {
		return raw
	}
	return m.prefix + "/" + raw
}

// IsGitHubHost 判断域名是否属于 GitHub 的下载域名。
func IsGitHubHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	switch h {
	case "github.com", "githubusercontent.com", "githubassets.com", "github.io":
		return true
	}
	for _, suf := range []string{".github.com", ".githubusercontent.com", ".githubassets.com"} {
		if strings.HasSuffix(h, suf) {
			return true
		}
	}
	return false
}

// 进程级默认镜像：由 app 在加载配置后设置，各抓取点不需要改签名。
var defMirror atomic.Pointer[Mirror]

// SetDefault 设置默认镜像；prefix 为空表示关闭加速。
func SetDefault(prefix string) { defMirror.Store(New(prefix)) }

// Default 返回当前默认镜像，可能是 nil。
func Default() *Mirror { return defMirror.Load() }

// Rewrite 用默认镜像改写地址。
func Rewrite(raw string) string { return Default().Rewrite(raw) }

// RewriteAll 用默认镜像改写任意 http(s) 地址。
func RewriteAll(raw string) string { return Default().RewriteAll(raw) }

// Prefix 返回默认镜像前缀，未配置时为空串。
func Prefix() string { return Default().Prefix() }

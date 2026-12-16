package collector

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
)

// ParseURI 解析 raw 来源的一行 URI（4.2 表格最后一行）。
// 无法识别或不在白名单的行返回错误，由调用方计入跳过。
func ParseURI(line, source string) (*model.Node, SkipReason, error) {
	s := strings.TrimSpace(line)
	if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "//") {
		return nil, SkipParse, fmt.Errorf("空行或注释")
	}
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok {
		return nil, SkipParse, fmt.Errorf("缺少 scheme")
	}
	switch strings.ToLower(scheme) {
	case "ss":
		return parseSSURI(rest, source)
	case "ssr":
		return parseSSRURI(rest, source)
	case "vmess":
		return parseVMessURI(rest, source)
	case "vless":
		return parseVLessURI(rest, source)
	case "trojan":
		return parseTrojanURI(rest, source)
	case "hysteria2", "hy2":
		return parseHy2URI(rest, source)
	case "hysteria":
		return parseHyURI(rest, source)
	case "snell":
		return parseSnellURI(rest, source)
	}
	return nil, SkipProtocol, fmt.Errorf("协议 %s 不在白名单", scheme)
}

func parseSSURI(rest, source string) (*model.Node, SkipReason, error) {
	// 两种形态：新版 method:pass@host:port（userinfo 为 base64），旧版整体 base64。
	body := rest
	if i := strings.IndexAny(body, "#"); i >= 0 {
		body = body[:i]
	}
	if !strings.Contains(body, "@") {
		dec, err := b64Decode(body)
		if err != nil {
			return nil, SkipParse, err
		}
		body = string(dec)
	}
	at := strings.LastIndex(body, "@")
	if at < 0 {
		return nil, SkipParse, fmt.Errorf("ss 缺少 @")
	}
	credRaw, hostPort := body[:at], body[at+1:]
	if credRaw == "" || hostPort == "" {
		return nil, SkipParse, fmt.Errorf("ss 结构不完整")
	}
	// 去掉查询参数（plugin=...）；目前只接受 plugin 参数里的三种插件。
	var query string
	if i := strings.IndexAny(hostPort, "?"); i >= 0 {
		query = hostPort[i+1:]
		hostPort = hostPort[:i]
	}
	cred, err := b64Decode(credRaw)
	if err != nil {
		// 少数客户端不加密 userinfo
		cred = []byte(credRaw)
	}
	method, password, ok := strings.Cut(string(cred), ":")
	if !ok {
		return nil, SkipParse, fmt.Errorf("ss 凭据格式错误")
	}
	host, port, err := splitHostPort(hostPort)
	if err != nil {
		return nil, SkipParse, err
	}
	n := &model.Node{
		Protocol: model.ProtoSS, Server: host, Port: port,
		Method: method, Password: password, Source: source,
	}
	if query != "" {
		if p := parseSSQueryPlugin(query); p != nil {
			n.Plugin = p
		}
	}
	return finish(n)
}

// parseSSQueryPlugin 解析 SIP002 的 plugin 参数：obfs-local;obfs=http;obfs-host=x
func parseSSQueryPlugin(query string) *model.Plugin {
	v, err := url.QueryUnescape(query)
	if err != nil {
		return nil
	}
	parts := strings.Split(v, "plugin=")
	if len(parts) < 2 {
		return nil
	}
	segs := strings.Split(parts[1], ";")
	name := segs[0]
	p := &model.Plugin{Name: name}
	for _, s := range segs[1:] {
		k, val, ok := strings.Cut(s, "=")
		if !ok {
			continue
		}
		switch name {
		case "obfs-local", "simple-obfs":
			p.Name = "obfs"
			switch k {
			case "obfs":
				p.Mode = val
			case "obfs-host":
				p.Host = val
			}
		case "v2ray-plugin":
			switch k {
			case "mode":
				p.Mode = val
			case "host":
				p.Host = val
			case "path":
				p.Path = val
			case "tls":
				p.TLS = val == "true" || val == ""
			}
		}
	}
	return p
}

func parseSSRURI(rest, source string) (*model.Node, SkipReason, error) {
	body := rest
	if i := strings.IndexAny(body, "#"); i >= 0 {
		body = body[:i]
	}
	raw, err := b64DecodeURL(body)
	if err != nil {
		return nil, SkipParse, err
	}
	// host:port:protocol:method:obfs:base64(password)/?params
	main, params, _ := strings.Cut(string(raw), "/?")
	segs := strings.Split(main, ":")
	if len(segs) < 6 {
		return nil, SkipParse, fmt.Errorf("ssr 字段不足")
	}
	port, err := strconv.Atoi(segs[1])
	if err != nil {
		return nil, SkipParse, fmt.Errorf("ssr 端口错误")
	}
	pw, err := b64DecodeURL(segs[5])
	if err != nil {
		return nil, SkipParse, fmt.Errorf("ssr 密码解码失败")
	}
	n := &model.Node{
		Protocol:    model.ProtoSSR,
		Server:      segs[0],
		Port:        port,
		SSRProtocol: segs[2],
		Method:      segs[3],
		SSRObfs:     segs[4],
		Password:    string(pw),
		Source:      source,
	}
	if params != "" {
		q, _ := url.ParseQuery(params)
		if v := q.Get("protoparam"); v != "" {
			if d, err := b64DecodeURL(v); err == nil {
				n.SSRProtocolParam = string(d)
			}
		}
		if v := q.Get("obfsparam"); v != "" {
			if d, err := b64DecodeURL(v); err == nil {
				n.SSRObfsParam = string(d)
			}
		}
	}
	return finish(n)
}

func parseVMessURI(rest, source string) (*model.Node, SkipReason, error) {
	dec, err := b64Decode(rest)
	if err != nil {
		return nil, SkipParse, err
	}
	var v struct {
		PS   string `json:"ps"`
		Add  string `json:"add"`
		Port any    `json:"port"`
		ID   string `json:"id"`
		Aid  any    `json:"aid"`
		Scy  string `json:"scy"`
		Net  string `json:"net"`
		Host string `json:"host"`
		Path string `json:"path"`
		TLS  string `json:"tls"`
		SNI  string `json:"sni"`
	}
	if err := json.Unmarshal(dec, &v); err != nil {
		return nil, SkipParse, fmt.Errorf("vmess json: %w", err)
	}
	n := &model.Node{
		Name: v.PS, Protocol: model.ProtoVMess, Server: v.Add,
		Port: toInt(v.Port), UUID: v.ID, AlterID: toInt(v.Aid),
		Security: orDefault(v.Scy, "auto"), Source: source,
	}
	netw := orDefault(v.Net, "tcp")
	if netw != "tcp" && netw != "ws" {
		return nil, SkipField, fmt.Errorf("vmess 传输 %s 不支持", netw)
	}
	n.Transport = &model.Transport{Type: netw, Path: v.Path, Host: v.Host}
	n.TLS = &model.TLS{Enabled: v.TLS == "tls", SNI: firstNonEmpty(v.SNI, v.Host)}
	return finish(n)
}

func parseVLessURI(rest, source string) (*model.Node, SkipReason, error) {
	u, err := url.Parse("vless://" + rest)
	if err != nil {
		return nil, SkipParse, err
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return nil, SkipParse, fmt.Errorf("vless 端口错误")
	}
	q := u.Query()
	netw := orDefault(q.Get("type"), "tcp")
	if netw != "tcp" && netw != "ws" {
		return nil, SkipField, fmt.Errorf("vless 传输 %s 不支持", netw)
	}
	n := &model.Node{
		Name: u.Fragment, Protocol: model.ProtoVLESS, Server: u.Hostname(), Port: port,
		UUID: u.User.Username(), Flow: q.Get("flow"), Source: source,
		Transport: &model.Transport{Type: netw, Path: q.Get("path"), Host: q.Get("host")},
		TLS: &model.TLS{
			Enabled:  q.Get("security") == "tls",
			SNI:      firstNonEmpty(q.Get("sni"), q.Get("host")),
			Insecure: q.Get("allowInsecure") == "1",
		},
	}
	if q.Get("security") == "reality" {
		return nil, SkipField, fmt.Errorf("reality 不支持")
	}
	return finish(n)
}

func parseTrojanURI(rest, source string) (*model.Node, SkipReason, error) {
	u, err := url.Parse("trojan://" + rest)
	if err != nil {
		return nil, SkipParse, err
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return nil, SkipParse, fmt.Errorf("trojan 端口错误")
	}
	q := u.Query()
	n := &model.Node{
		Name: u.Fragment, Protocol: model.ProtoTrojan, Server: u.Hostname(), Port: port,
		Password: u.User.Username(), Source: source,
		Transport: &model.Transport{Type: "tcp"},
		TLS: &model.TLS{
			Enabled:  true,
			SNI:      firstNonEmpty(q.Get("sni"), q.Get("peer"), u.Hostname()),
			Insecure: q.Get("allowInsecure") == "1",
			ALPN:     splitCSV(q.Get("alpn")),
		},
	}
	n.SNI = n.TLS.SNI
	n.Insecure = n.TLS.Insecure
	n.ALPN = n.TLS.ALPN
	return finish(n)
}

func parseHy2URI(rest, source string) (*model.Node, SkipReason, error) {
	u, err := url.Parse("hysteria2://" + rest)
	if err != nil {
		return nil, SkipParse, err
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return nil, SkipParse, fmt.Errorf("hysteria2 端口错误")
	}
	q := u.Query()
	n := &model.Node{
		Name: u.Fragment, Protocol: model.ProtoHy2, Server: u.Hostname(), Port: port,
		Auth: u.User.Username(), Source: source,
		SNI:      q.Get("sni"),
		Insecure: q.Get("insecure") == "1",
		Obfs:     q.Get("obfs-password"),
	}
	n.TLS = &model.TLS{Enabled: true, SNI: n.SNI, Insecure: n.Insecure}
	return finish(n)
}

func parseHyURI(rest, source string) (*model.Node, SkipReason, error) {
	u, err := url.Parse("hysteria://" + rest)
	if err != nil {
		return nil, SkipParse, err
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return nil, SkipParse, fmt.Errorf("hysteria 端口错误")
	}
	q := u.Query()
	n := &model.Node{
		Name: u.Fragment, Protocol: model.ProtoHy, Server: u.Hostname(), Port: port,
		AuthStr:  firstNonEmpty(q.Get("auth"), u.User.Username()),
		SNI:      firstNonEmpty(q.Get("peer"), q.Get("sni")),
		Insecure: q.Get("insecure") == "1",
		UpMbps:   toInt(q.Get("upmbps")),
		DownMbps: toInt(q.Get("downmbps")),
		Source:   source,
	}
	n.TLS = &model.TLS{Enabled: true, SNI: n.SNI, Insecure: n.Insecure}
	return finish(n)
}

func parseSnellURI(rest, source string) (*model.Node, SkipReason, error) {
	u, err := url.Parse("snell://" + rest)
	if err != nil {
		return nil, SkipParse, err
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return nil, SkipParse, fmt.Errorf("snell 端口错误")
	}
	q := u.Query()
	n := &model.Node{
		Name: u.Fragment, Protocol: model.ProtoSnell, Server: u.Hostname(), Port: port,
		PSK: u.User.Username(), Version: toInt(orDefault(q.Get("version"), "3")),
		Obfs: q.Get("obfs"), ObfsHost: q.Get("obfs-host"), Source: source,
	}
	return finish(n)
}

// finish 统一做规范化、校验和 ID 计算。
func finish(n *model.Node) (*model.Node, SkipReason, error) {
	n.Normalize()
	if err := n.Validate(); err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "plugin"):
			return nil, SkipPlugin, err
		case strings.Contains(msg, "unsupported"):
			return nil, SkipField, err
		}
		return nil, SkipInvalid, err
	}
	n.ComputeID()
	return n, "", nil
}

func splitHostPort(s string) (string, int, error) {
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return "", 0, fmt.Errorf("缺少端口")
	}
	port, err := strconv.Atoi(s[i+1:])
	if err != nil {
		return "", 0, fmt.Errorf("端口不是数字: %q", s[i+1:])
	}
	return strings.Trim(s[:i], "[]"), port, nil
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// b64Decode 兼容标准与 URL 安全两种字母表，并容忍缺失的 padding。
// 真实数据里的 base64 常按 76 列折行（CRLF），必须先去掉所有空白字符，
// 否则标准库直接报 illegal character。
func b64Decode(s string) ([]byte, error) {
	s = strings.Join(strings.Fields(s), "")
	if s == "" {
		return nil, fmt.Errorf("空内容")
	}
	if d, err := base64.StdEncoding.DecodeString(padB64(s)); err == nil {
		return d, nil
	}
	if d, err := base64.URLEncoding.DecodeString(padB64(s)); err == nil {
		return d, nil
	}
	if d, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return d, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

func b64DecodeURL(s string) ([]byte, error) { return b64Decode(s) }

func padB64(s string) string {
	if m := len(s) % 4; m != 0 {
		s += strings.Repeat("=", 4-m)
	}
	return s
}

package collector

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
	"gopkg.in/yaml.v3"
)

// SkipReason 是 4.8 规定的跳过原因，用于摘要统计。
type SkipReason string

const (
	SkipProtocol SkipReason = "unsupported_protocol"
	SkipField    SkipReason = "unsupported_field"
	SkipPlugin   SkipReason = "unsupported_plugin"
	SkipEmpty    SkipReason = "empty_dir"
	SkipParse    SkipReason = "parse_error"
	SkipInvalid  SkipReason = "invalid_node"
)

// ClashConfig 只取 proxies，其余字段按 4.9 全部丢弃。
type ClashConfig struct {
	Proxies []map[string]any `yaml:"proxies"`
}

// ParseClash 解析 clash / mihomo 配置的 proxies[]。
// 返回可直接入库的节点、跳过原因计数、以及被丢弃的顶层键（供调用方统计）。
func ParseClash(data []byte, source string) (nodes []model.Node, skipped map[SkipReason]int, droppedKeys []string, err error) {
	skipped = map[SkipReason]int{}
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, skipped, nil, fmt.Errorf("yaml 解析失败: %w", err)
	}
	if raw == nil {
		return nil, skipped, nil, fmt.Errorf("空文档")
	}
	// 记录被丢弃的顶层键，便于用户知道"导入只取 nodes"这句话的实际影响。
	for k := range raw {
		if k != "proxies" {
			droppedKeys = append(droppedKeys, k)
		}
	}
	list, _ := raw["proxies"].([]any)
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			skipped[SkipParse]++
			continue
		}
		n, reason := clashNode(m, source)
		if reason != "" {
			skipped[reason]++
			continue
		}
		nodes = append(nodes, *n)
	}
	return nodes, skipped, droppedKeys, nil
}

// clashNode 把一条 proxies 记录转成内部节点；reason 非空表示跳过。
func clashNode(m map[string]any, source string) (*model.Node, SkipReason) {
	// 4.9：含不可表达字段的节点整条跳过，不降级导入。
	if _, ok := m["reality-opts"]; ok {
		return nil, SkipField
	}
	if _, ok := m["smux"]; ok {
		return nil, SkipField
	}
	if _, ok := m["shadow-tls"]; ok {
		return nil, SkipField
	}
	if _, ok := m["client-fingerprint"]; ok {
		return nil, SkipField
	}

	typ := strings.ToLower(str(m["type"]))
	network := strings.ToLower(str(m["network"]))
	if network != "" && network != "tcp" && network != "ws" {
		return nil, SkipField
	}

	n := &model.Node{
		Name:   str(m["name"]),
		Server: str(m["server"]),
		Port:   toInt(m["port"]),
		Source: source,
		UDP:    toBool(m["udp"]),
	}
	switch typ {
	case "ss":
		n.Protocol = model.ProtoSS
		n.Method = str(m["cipher"])
		n.Password = str(m["password"])
		if p, ok := m["plugin"]; ok && str(p) != "" {
			pl, reason := clashPlugin(str(p), m["plugin-opts"])
			if reason != "" {
				return nil, reason
			}
			n.Plugin = pl
		}
	case "ssr":
		n.Protocol = model.ProtoSSR
		n.Method = str(m["cipher"])
		n.Password = str(m["password"])
		n.SSRProtocol = str(m["protocol"])
		n.SSRProtocolParam = str(m["protocol-param"])
		n.SSRObfs = str(m["obfs"])
		n.SSRObfsParam = str(m["obfs-param"])
	case "vmess":
		n.Protocol = model.ProtoVMess
		n.UUID = str(m["uuid"])
		n.AlterID = toInt(m["alterId"])
		n.Security = orDefault(str(m["cipher"]), "auto")
		n.Transport = clashTransport(network, m["ws-opts"])
	case "vless":
		n.Protocol = model.ProtoVLESS
		n.UUID = str(m["uuid"])
		n.Flow = str(m["flow"])
		n.Transport = clashTransport(network, m["ws-opts"])
	case "trojan":
		n.Protocol = model.ProtoTrojan
		n.Password = str(m["password"])
		n.Transport = clashTransport(network, m["ws-opts"])
	case "hysteria":
		n.Protocol = model.ProtoHy
		n.AuthStr = firstNonEmpty(str(m["auth-str"]), str(m["auth"]))
		n.UpMbps = parseMbps(m["up"])
		n.DownMbps = parseMbps(m["down"])
		n.Obfs = str(m["obfs"])
	case "hysteria2":
		n.Protocol = model.ProtoHy2
		n.Auth = str(m["password"])
		if n.Auth == "" {
			n.Auth = str(m["auth"])
		}
		n.Obfs = str(m["obfs"])
		n.UpMbps = parseMbps(m["up"])
		n.DownMbps = parseMbps(m["down"])
	case "snell":
		n.Protocol = model.ProtoSnell
		n.PSK = str(m["psk"])
		n.Version = toInt(m["version"])
		if n.Version == 0 {
			n.Version = 1
		}
		if o := str(m["obfs-opts"]); o != "" {
			if opts, ok := m["obfs-opts"].(map[string]any); ok {
				n.Obfs = str(opts["mode"])
				n.ObfsHost = str(opts["host"])
			}
		}
	case "mieru":
		n.Protocol = model.ProtoMieru
		n.Username = str(m["username"])
		n.Password = str(m["password"])
		n.Transport = model.NewTransportString(stringOr(str(m["transport"]), "TCP"))
		n.Multiplexing = str(m["multiplexing"])
	case "socks5":
		n.Protocol = model.ProtoSOCKS5
		n.Username = str(m["username"])
		n.Password = str(m["password"])
	case "http":
		n.Protocol = model.ProtoHTTP
		n.Username = str(m["username"])
		n.Password = str(m["password"])
	default:
		return nil, SkipProtocol
	}

	// TLS 与 SNI：clash 里 sni 可能出现在顶层或 tls 下，也可能叫 servername。
	tlsOn := toBool(m["tls"])
	sni := firstNonEmpty(str(m["servername"]), str(m["sni"]))
	// SS/SSR/socks5/http 没有 TLS 层，不要给它们写一个空 tls 对象。
	usesTLS := typ == "vmess" || typ == "vless" || typ == "trojan" ||
		typ == "hysteria" || typ == "hysteria2" || typ == "snell" || typ == "mieru"
	if usesTLS || tlsOn {
		n.TLS = &model.TLS{
			Enabled:  tlsOn || typ == "trojan" || typ == "hysteria" || typ == "hysteria2",
			SNI:      sni,
			Insecure: toBool(m["skip-cert-verify"]),
			ALPN:     toStrSlice(m["alpn"]),
		}
	}
	if n.SNI == "" {
		n.SNI = sni
	}
	if typ == "trojan" || typ == "hysteria" || typ == "hysteria2" {
		n.Insecure = toBool(m["skip-cert-verify"])
		n.ALPN = toStrSlice(m["alpn"])
	}

	n.Normalize()
	if err := n.Validate(); err != nil {
		if strings.Contains(err.Error(), "plugin") {
			return nil, SkipPlugin
		}
		return nil, SkipField
	}
	n.ComputeID()
	return n, ""
}

func clashTransport(network string, wsOpts any) *model.Transport {
	t := &model.Transport{Type: "tcp"}
	if network == "ws" {
		t.Type = "ws"
		if opts, ok := wsOpts.(map[string]any); ok {
			t.Path = str(opts["path"])
			if h, ok := opts["headers"].(map[string]any); ok {
				t.Host = firstNonEmpty(str(h["Host"]), str(h["host"]))
			}
		}
	}
	return t
}

// clashPlugin 只接受 obfs / v2ray-plugin / kcptun（4.4）。
func clashPlugin(name string, opts any) (*model.Plugin, SkipReason) {
	p := &model.Plugin{Name: name}
	o, _ := opts.(map[string]any)
	switch name {
	case "obfs":
		p.Mode = orDefault(str(o["mode"]), "http")
		p.Host = str(o["host"])
	case "v2ray-plugin":
		p.Mode = orDefault(str(o["mode"]), "websocket")
		p.Host = str(o["host"])
		p.Path = str(o["path"])
		p.TLS = toBool(o["tls"])
		if toBool(o["mux"]) {
			return nil, SkipField
		}
	case "kcptun":
		p.Key = str(o["key"])
		p.MTU = toInt(o["mtu"])
		p.TCP = toBool(o["tcp"])
		p.NoComp = toBool(o["nocomp"])
		p.Crypt = str(o["crypt"])
	default:
		return nil, SkipPlugin
	}
	return p, ""
}

// ---- 弱类型读取工具：YAML 解出来的 any 可能是 string/int/bool/float ----

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return fmt.Sprint(v)
}

func stringOr(v, def string) string { return orDefault(v, def) }

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	}
	return 0
}

func toBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(x, "true")
	case int:
		return x != 0
	}
	return false
}

func toStrSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s := str(e); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if x == "" {
			return nil
		}
		return []string{x}
	}
	return nil
}

// parseMbps 把 "11 Mbps" / 11 / "11" 统一成整数 Mbps。
func parseMbps(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(x), "Mbps"))
		n, _ := strconv.Atoi(strings.TrimSpace(s))
		return n
	}
	return 0
}

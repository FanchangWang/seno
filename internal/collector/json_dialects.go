package collector

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/FanchangWang/seno/internal/model"
)

// ParseJSONDialect 按 4.2 的方言分派。dialect 取值与 sources.yaml 里保持一致。
func ParseJSONDialect(dialect string, data []byte, source string) ([]model.Node, SkipReason, error) {
	switch dialect {
	case "xray", "v2rayN", "xrayN":
		return parseXray(data, source)
	case "singbox":
		return parseSingbox(data, source)
	case "hysteria":
		return parseHysteria(data, source, model.ProtoHy)
	case "hysteria2":
		return parseHysteria(data, source, model.ProtoHy2)
	case "trojan":
		return parseTrojanGo(data, source)
	case "SS":
		return parseSSConfigs(data, source)
	case "ssr", "ssr-wj":
		return parseSSRConfigs(data, source)
	case "mieru":
		return parseMieru(data, source)
	}
	return nil, SkipParse, fmt.Errorf("未知方言 %q", dialect)
}

// parseXray 取 outbounds 中第一个非 freedom/blackhole/direct 的出站。
func parseXray(data []byte, source string) ([]model.Node, SkipReason, error) {
	var cfg struct {
		Outbounds []struct {
			Protocol string          `json:"protocol"`
			Settings json.RawMessage `json:"settings"`
			Stream   *struct {
				Network     string `json:"network"`
				Security    string `json:"security"`
				TLSSettings *struct {
					ServerName    string   `json:"serverName"`
					AllowInsecure bool     `json:"allowInsecure"`
					ALPN          []string `json:"alpn"`
				} `json:"tlsSettings"`
				WSSettings *struct {
					Path    string            `json:"path"`
					Headers map[string]string `json:"headers"`
				} `json:"wsSettings"`
			} `json:"streamSettings"`
		} `json:"outbounds"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, SkipParse, err
	}
	for _, ob := range cfg.Outbounds {
		switch strings.ToLower(ob.Protocol) {
		case "freedom", "blackhole", "direct", "dns":
			continue
		}
		n, reason, err := xrayOutbound(ob.Protocol, ob.Settings, ob.Stream, source)
		if err != nil {
			return nil, reason, err
		}
		return []model.Node{*n}, "", nil
	}
	return nil, SkipEmpty, fmt.Errorf("没有可用的 outbound")
}

func xrayOutbound(protocol string, settings json.RawMessage, stream any, source string) (*model.Node, SkipReason, error) {
	type streamT = struct {
		Network     string `json:"network"`
		Security    string `json:"security"`
		TLSSettings *struct {
			ServerName    string   `json:"serverName"`
			AllowInsecure bool     `json:"allowInsecure"`
			ALPN          []string `json:"alpn"`
		} `json:"tlsSettings"`
		WSSettings *struct {
			Path    string            `json:"path"`
			Headers map[string]string `json:"headers"`
		} `json:"wsSettings"`
	}
	st, _ := stream.(*streamT)

	switch strings.ToLower(protocol) {
	case "vmess":
		var s struct {
			VNext []struct {
				Address string `json:"address"`
				Port    int    `json:"port"`
				Users   []struct {
					ID       string `json:"id"`
					AlterID  int    `json:"alterId"`
					Security string `json:"security"`
				} `json:"users"`
			} `json:"vnext"`
		}
		if err := json.Unmarshal(settings, &s); err != nil || len(s.VNext) == 0 || len(s.VNext[0].Users) == 0 {
			return nil, SkipParse, fmt.Errorf("vmess settings 无法解析")
		}
		v := s.VNext[0]
		n := &model.Node{
			Protocol: model.ProtoVMess, Server: v.Address, Port: v.Port,
			UUID: v.Users[0].ID, AlterID: v.Users[0].AlterID,
			Security: orDefault(v.Users[0].Security, "auto"), Source: source,
		}
		applyStream(n, st)
		return finish(n)
	case "vless":
		var s struct {
			VNext []struct {
				Address string `json:"address"`
				Port    int    `json:"port"`
				Users   []struct {
					ID   string `json:"id"`
					Flow string `json:"flow"`
				} `json:"users"`
			} `json:"vnext"`
		}
		if err := json.Unmarshal(settings, &s); err != nil || len(s.VNext) == 0 || len(s.VNext[0].Users) == 0 {
			return nil, SkipParse, fmt.Errorf("vless settings 无法解析")
		}
		v := s.VNext[0]
		n := &model.Node{
			Protocol: model.ProtoVLESS, Server: v.Address, Port: v.Port,
			UUID: v.Users[0].ID, Flow: v.Users[0].Flow, Source: source,
		}
		if st != nil && st.Security == "reality" {
			return nil, SkipField, fmt.Errorf("reality 不支持")
		}
		applyStream(n, st)
		return finish(n)
	case "trojan":
		var s struct {
			Servers []struct {
				Address  string `json:"address"`
				Port     int    `json:"port"`
				Password string `json:"password"`
			} `json:"servers"`
		}
		if err := json.Unmarshal(settings, &s); err != nil || len(s.Servers) == 0 {
			return nil, SkipParse, fmt.Errorf("trojan settings 无法解析")
		}
		v := s.Servers[0]
		n := &model.Node{
			Protocol: model.ProtoTrojan, Server: v.Address, Port: v.Port,
			Password: v.Password, Source: source,
			TLS: &model.TLS{Enabled: true, SNI: v.Address},
		}
		n.SNI = v.Address
		applyStream(n, st)
		return finish(n)
	case "shadowsocks":
		var s struct {
			Servers []struct {
				Address  string `json:"address"`
				Port     int    `json:"port"`
				Password string `json:"password"`
				Method   string `json:"method"`
			} `json:"servers"`
		}
		if err := json.Unmarshal(settings, &s); err != nil || len(s.Servers) == 0 {
			return nil, SkipParse, fmt.Errorf("ss settings 无法解析")
		}
		v := s.Servers[0]
		n := &model.Node{
			Protocol: model.ProtoSS, Server: v.Address, Port: v.Port,
			Password: v.Password, Method: v.Method, Source: source,
		}
		return finish(n)
	case "socks", "socks5", "http":
		var s struct {
			Servers []struct {
				Address string `json:"address"`
				Port    int    `json:"port"`
				Users   []struct {
					User string `json:"user"`
					Pass string `json:"pass"`
				} `json:"users"`
			} `json:"servers"`
		}
		if err := json.Unmarshal(settings, &s); err != nil || len(s.Servers) == 0 {
			return nil, SkipParse, fmt.Errorf("%s settings 无法解析", protocol)
		}
		v := s.Servers[0]
		n := &model.Node{Server: v.Address, Port: v.Port, Source: source}
		if strings.HasPrefix(strings.ToLower(protocol), "socks") {
			n.Protocol = model.ProtoSOCKS5
		} else {
			n.Protocol = model.ProtoHTTP
		}
		if len(v.Users) > 0 {
			n.Username = v.Users[0].User
			n.Password = v.Users[0].Pass
		}
		return finish(n)
	}
	return nil, SkipProtocol, fmt.Errorf("xray 协议 %q 不在白名单", protocol)
}

func applyStream(n *model.Node, st any) {
	type streamT = struct {
		Network     string `json:"network"`
		Security    string `json:"security"`
		TLSSettings *struct {
			ServerName    string   `json:"serverName"`
			AllowInsecure bool     `json:"allowInsecure"`
			ALPN          []string `json:"alpn"`
		} `json:"tlsSettings"`
		WSSettings *struct {
			Path    string            `json:"path"`
			Headers map[string]string `json:"headers"`
		} `json:"wsSettings"`
	}
	s, ok := st.(*streamT)
	if !ok || s == nil {
		n.Transport = &model.Transport{Type: "tcp"}
		n.TLS = &model.TLS{Enabled: n.TLS != nil && n.TLS.Enabled}
		return
	}
	netw := orDefault(s.Network, "tcp")
	n.Transport = &model.Transport{Type: netw}
	if s.WSSettings != nil {
		n.Transport.Path = s.WSSettings.Path
		for k, v := range s.WSSettings.Headers {
			if strings.EqualFold(k, "host") {
				n.Transport.Host = v
			}
		}
	}
	tls := &model.TLS{Enabled: s.Security == "tls"}
	if s.TLSSettings != nil {
		tls.SNI = s.TLSSettings.ServerName
		tls.Insecure = s.TLSSettings.AllowInsecure
		tls.ALPN = s.TLSSettings.ALPN
	}
	n.TLS = tls
	if n.SNI == "" {
		n.SNI = tls.SNI
	}
}

// parseSingbox 取 outbounds 中第一个协议可识别的出站。
func parseSingbox(data []byte, source string) ([]model.Node, SkipReason, error) {
	var cfg struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, SkipParse, err
	}
	for _, ob := range cfg.Outbounds {
		n, reason, err := singboxOutbound(ob, source)
		if err == nil {
			return []model.Node{*n}, "", nil
		}
		if reason == SkipProtocol {
			continue
		}
		// 第一个"协议可识别但解析失败"的出站直接报错，避免静默跳过。
		return nil, reason, err
	}
	return nil, SkipEmpty, fmt.Errorf("没有可用 outbound")
}

func singboxOutbound(ob map[string]any, source string) (*model.Node, SkipReason, error) {
	typ := strings.ToLower(str(ob["type"]))
	n := &model.Node{
		Server: str(ob["server"]),
		Port:   toInt(ob["server_port"]),
		Source: source,
	}
	switch typ {
	case "shadowsocks":
		n.Protocol = model.ProtoSS
		n.Method = str(ob["method"])
		n.Password = str(ob["password"])
		if p, ok := ob["plugin"]; ok && str(p) != "" {
			pl := &model.Plugin{Name: str(p), Mode: str(ob["plugin_opts"])}
			if pl.Name != "obfs" && pl.Name != "v2ray-plugin" && pl.Name != "kcptun" {
				return nil, SkipPlugin, fmt.Errorf("插件 %q 不支持", pl.Name)
			}
			n.Plugin = pl
		}
	case "vmess":
		n.Protocol = model.ProtoVMess
		n.UUID = str(ob["uuid"])
		n.AlterID = toInt(ob["alter_id"])
		n.Security = orDefault(str(ob["security"]), "auto")
	case "vless":
		n.Protocol = model.ProtoVLESS
		n.UUID = str(ob["uuid"])
		n.Flow = str(ob["flow"])
	case "trojan":
		n.Protocol = model.ProtoTrojan
		n.Password = str(ob["password"])
	case "hysteria", "hysteria2":
		if typ == "hysteria" {
			n.Protocol = model.ProtoHy
			n.AuthStr = firstNonEmpty(str(ob["auth_str"]), str(ob["auth"]))
		} else {
			n.Protocol = model.ProtoHy2
			n.Auth = str(ob["password"])
		}
		n.UpMbps = toInt(ob["up_mbps"])
		n.DownMbps = toInt(ob["down_mbps"])
		n.SNI = str(ob["server_name"])
		n.Insecure = toBool(ob["insecure"])
	case "snell":
		n.Protocol = model.ProtoSnell
		n.PSK = str(ob["psk"])
		n.Version = toInt(ob["version"])
	case "socks", "http":
		if typ == "socks" {
			n.Protocol = model.ProtoSOCKS5
		} else {
			n.Protocol = model.ProtoHTTP
		}
		n.Username = str(ob["username"])
		n.Password = str(ob["password"])
	default:
		return nil, SkipProtocol, fmt.Errorf("singbox 协议 %q 不在白名单", typ)
	}

	if tr, ok := ob["transport"].(map[string]any); ok {
		n.Transport = &model.Transport{Type: str(tr["type"]), Path: str(tr["path"])}
		if h, ok := tr["headers"].(map[string]any); ok {
			n.Transport.Host = firstNonEmpty(str(h["Host"]), str(h["host"]))
		}
	} else if n.Protocol == model.ProtoVMess || n.Protocol == model.ProtoVLESS || n.Protocol == model.ProtoTrojan {
		n.Transport = &model.Transport{Type: "tcp"}
	}
	if tls, ok := ob["tls"].(map[string]any); ok {
		n.TLS = &model.TLS{
			Enabled:  toBool(tls["enabled"]),
			SNI:      str(tls["server_name"]),
			Insecure: toBool(tls["insecure"]),
			ALPN:     toStrSlice(tls["alpn"]),
		}
		if n.SNI == "" {
			n.SNI = n.TLS.SNI
		}
	} else if n.Protocol == model.ProtoTrojan {
		n.TLS = &model.TLS{Enabled: true}
	}
	return finish(n)
}

// parseHysteria 处理 hysteria 1/2 的客户端 JSON（整个对象）。
// 真实配置里字段层级不一致：hysteria 用 server_name/alpn 顶层字段，
// hysteria2 用 tls.sni 与 bandwidth.up/down，这里统一按 map 读。
func parseHysteria(data []byte, source, protocol string) ([]model.Node, SkipReason, error) {
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, SkipParse, err
	}
	server := str(cfg["server"])
	host, port, err := splitHostPort(server)
	if err != nil {
		return nil, SkipParse, fmt.Errorf("server 字段无法解析(%q): %w", server, err)
	}

	tlsMap, _ := cfg["tls"].(map[string]any)
	sni := firstNonEmpty(str(cfg["sni"]), str(cfg["server_name"]), str(tlsMap["sni"]), str(tlsMap["server_name"]))
	insecure := toBool(cfg["insecure"]) || toBool(tlsMap["insecure"])
	alpn := toStrSlice(cfg["alpn"])
	if len(alpn) == 0 {
		alpn = toStrSlice(tlsMap["alpn"])
	}

	up := parseMbps(cfg["up"])
	down := parseMbps(cfg["down"])
	if bw, ok := cfg["bandwidth"].(map[string]any); ok {
		if up == 0 {
			up = parseMbps(bw["up"])
		}
		if down == 0 {
			down = parseMbps(bw["down"])
		}
	}

	n := &model.Node{
		Protocol: protocol, Server: host, Port: port, Source: source,
		SNI: sni, Insecure: insecure, ALPN: alpn,
		UpMbps: up, DownMbps: down,
	}
	if protocol == model.ProtoHy {
		n.AuthStr = firstNonEmpty(str(cfg["auth_str"]), str(cfg["auth"]))
	} else {
		n.Auth = firstNonEmpty(str(cfg["auth"]), str(cfg["auth_str"]))
	}
	// hysteria2 的 obfs 是对象：{"type":"salamander","salamander":{"password":"x"}}
	if o, ok := cfg["obfs"].(map[string]any); ok {
		if s, ok := o["salamander"].(map[string]any); ok {
			n.Obfs = str(s["password"])
		}
	} else if v := str(cfg["obfs"]); v != "" {
		n.Obfs = v
	}
	n.TLS = &model.TLS{Enabled: true, SNI: sni, Insecure: insecure, ALPN: alpn}
	node, reason, err := finish(n)
	if node == nil {
		return nil, reason, err
	}
	return []model.Node{*node}, "", nil
}

// parseTrojanGo 处理 trojan-go 客户端配置。
func parseTrojanGo(data []byte, source string) ([]model.Node, SkipReason, error) {
	var cfg struct {
		RemoteAddr string          `json:"remote_addr"`
		RemotePort int             `json:"remote_port"`
		Password   json.RawMessage `json:"password"`
		SSL        struct {
			SNI    string `json:"sni"`
			Verify bool   `json:"verify"`
		} `json:"ssl"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, SkipParse, err
	}
	// password 在 trojan-go 里既可能是字符串也可能是数组。
	pw := ""
	var one string
	if err := json.Unmarshal(cfg.Password, &one); err == nil {
		pw = one
	} else {
		var many []string
		if err := json.Unmarshal(cfg.Password, &many); err == nil && len(many) > 0 {
			pw = many[0]
		}
	}
	n := &model.Node{
		Protocol: model.ProtoTrojan, Server: cfg.RemoteAddr, Port: cfg.RemotePort,
		Password: pw, Source: source,
		SNI: firstNonEmpty(cfg.SSL.SNI, cfg.RemoteAddr), Insecure: !cfg.SSL.Verify,
	}
	n.TLS = &model.TLS{Enabled: true, SNI: n.SNI, Insecure: n.Insecure}
	n.Transport = &model.Transport{Type: "tcp"}
	node, reason, err := finish(n)
	if node == nil {
		return nil, reason, err
	}
	return []model.Node{*node}, "", nil
}

// ssConfig 覆盖 ipupdate 的 SS / ssr 目录里 configs[] 的字段。
type ssConfig struct {
	Server       string `json:"server"`
	ServerPort   int    `json:"server_port"`
	Password     string `json:"password"`
	Method       string `json:"method"`
	Plugin       string `json:"plugin"`
	PluginOpts   string `json:"plugin_opts"`
	SSRProtocol  string `json:"protocol"`
	SSRProtoParm string `json:"protocol_param"`
	SSRObfs      string `json:"obfs"`
	SSRObfsParm  string `json:"obfs_param"`
}

func decodeConfigs(data []byte) ([]ssConfig, error) {
	var wrap struct {
		Configs []ssConfig `json:"configs"`
	}
	if err := json.Unmarshal(data, &wrap); err == nil && len(wrap.Configs) > 0 {
		return wrap.Configs, nil
	}
	var single ssConfig
	if err := json.Unmarshal(data, &single); err == nil && single.Server != "" {
		return []ssConfig{single}, nil
	}
	return nil, fmt.Errorf("configs[] 为空")
}

func parseSSConfigs(data []byte, source string) ([]model.Node, SkipReason, error) {
	cfg, err := decodeConfigs(data)
	if err != nil {
		return nil, SkipParse, err
	}
	n := &model.Node{
		Protocol: model.ProtoSS, Server: cfg[0].Server, Port: cfg[0].ServerPort,
		Method: cfg[0].Method, Password: cfg[0].Password, Source: source,
	}
	if cfg[0].Plugin != "" {
		name := normalizeObfs(cfg[0].Plugin)
		if name != "obfs" && name != "v2ray-plugin" && name != "kcptun" {
			return nil, SkipPlugin, fmt.Errorf("插件 %q 不支持", cfg[0].Plugin)
		}
		// v2ray-plugin 的 mux 属于不可表达字段（4.9），整条跳过而不是忽略。
		if strings.Contains(cfg[0].PluginOpts, "mux=") {
			return nil, SkipField, fmt.Errorf("v2ray-plugin mux 不支持")
		}
		pl := &model.Plugin{Name: name}
		for _, seg := range strings.Split(cfg[0].PluginOpts, ";") {
			k, v, ok := strings.Cut(seg, "=")
			if !ok {
				// 独立开关，如 "tls"
				if strings.TrimSpace(seg) == "tls" {
					pl.TLS = true
				}
				continue
			}
			switch k {
			case "obfs":
				pl.Mode = v
			case "obfs-host":
				pl.Host = v
			case "host":
				pl.Host = v
			case "path":
				pl.Path = v
			case "tls":
				pl.TLS = v == "true" || v == "1"
			case "mode":
				pl.Mode = v
			}
		}
		if pl.Name == "obfs" && pl.Mode == "" {
			pl.Mode = "http"
		}
		n.Plugin = pl
	}
	node, reason, err := finish(n)
	if node == nil {
		return nil, reason, err
	}
	return []model.Node{*node}, "", nil
}

func normalizeObfs(name string) string {
	// 有些配置直接写插件可执行文件名：v2ray-plugin.exe / obfs-local.exe
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".exe")
	switch name {
	case "obfs-local", "simple-obfs", "obfs":
		return "obfs"
	case "v2ray", "v2ray-plugin":
		return "v2ray-plugin"
	case "kcptun", "kcptun-client":
		return "kcptun"
	}
	return name
}

func parseSSRConfigs(data []byte, source string) ([]model.Node, SkipReason, error) {
	cfg, err := decodeConfigs(data)
	if err != nil {
		return nil, SkipParse, err
	}
	c := cfg[0]
	n := &model.Node{
		Protocol: model.ProtoSSR, Server: c.Server, Port: c.ServerPort,
		Method: c.Method, Password: c.Password, Source: source,
		SSRProtocol:      orDefault(c.SSRProtocol, "origin"),
		SSRProtocolParam: c.SSRProtoParm,
		SSRObfs:          orDefault(c.SSRObfs, "plain"),
		SSRObfsParam:     c.SSRObfsParm,
	}
	node, reason, err := finish(n)
	if node == nil {
		return nil, reason, err
	}
	return []model.Node{*node}, "", nil
}

// parseMieru 解析 mieru 客户端配置：profiles[].servers[] + 每个 server 的 portBindings。
// ipupdate 的 ipp/mieru/<n>/config.json 就是这种格式，旧实现没有这条方言分支。
func parseMieru(data []byte, source string) ([]model.Node, SkipReason, error) {
	var cfg struct {
		Profiles []struct {
			User struct {
				Name     string `json:"name"`
				Password string `json:"password"`
			} `json:"user"`
			Servers []struct {
				IPAddress    string `json:"ipAddress"`
				DomainName   string `json:"domainName"`
				PortBindings []struct {
					Port      int    `json:"port"`
					PortRange string `json:"portRange"`
					Protocol  string `json:"protocol"`
				} `json:"portBindings"`
			} `json:"servers"`
			Multiplexing struct {
				Level string `json:"level"`
			} `json:"multiplexing"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, SkipParse, err
	}
	var out []model.Node
	for _, p := range cfg.Profiles {
		for _, sv := range p.Servers {
			host := strings.TrimSpace(sv.IPAddress)
			if host == "" {
				host = strings.TrimSpace(sv.DomainName)
			}
			if host == "" || len(sv.PortBindings) == 0 {
				continue
			}
			b := sv.PortBindings[0]
			port := b.Port
			if port <= 0 && b.PortRange != "" {
				// 形如 20000-20100，取起始端口。
				if lo, _, ok := strings.Cut(b.PortRange, "-"); ok {
					port, _ = strconv.Atoi(strings.TrimSpace(lo))
				} else {
					port, _ = strconv.Atoi(strings.TrimSpace(b.PortRange))
				}
			}
			if port <= 0 {
				continue
			}
			transport := "TCP"
			if strings.EqualFold(b.Protocol, "UDP") {
				transport = "UDP"
			}
			n := model.Node{
				Protocol:     model.ProtoMieru,
				Server:       host,
				Port:         port,
				Username:     p.User.Name,
				Password:     p.User.Password,
				Multiplexing: strings.ToUpper(strings.TrimSpace(p.Multiplexing.Level)),
				Transport:    model.NewTransportString(transport),
				Source:       source,
			}
			n.Normalize()
			if err := n.Validate(); err != nil {
				continue
			}
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, SkipParse, fmt.Errorf("mieru 配置里没有可用节点")
	}
	return out, "", nil
}

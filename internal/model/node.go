// Package model 定义节点数据模型与身份键规则（需求 3.2 / 4.5）。
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// 协议常量。只包含需求 4.3 白名单里的协议，其余一律不入库。
const (
	ProtoSS     = "shadowsocks"
	ProtoSSR    = "shadowsocksr"
	ProtoVMess  = "vmess"
	ProtoVLESS  = "vless"
	ProtoTrojan = "trojan"
	ProtoHy     = "hysteria"
	ProtoHy2    = "hysteria2"
	ProtoSnell  = "snell"
	ProtoMieru  = "mieru"
	ProtoSOCKS5 = "socks5"
	ProtoHTTP   = "http"
)

// Plugin 是 shadowsocks 的三种传输插件，其他插件不入库。
type Plugin struct {
	Name string `json:"name"`
	Mode string `json:"mode,omitempty"`
	Host string `json:"host,omitempty"`
	Path string `json:"path,omitempty"`
	TLS  bool   `json:"tls,omitempty"`
	// kcptun
	Key    string `json:"key,omitempty"`
	MTU    int    `json:"mtu,omitempty"`
	TCP    bool   `json:"tcp,omitempty"`
	NoComp bool   `json:"nocomp,omitempty"`
	Crypt  string `json:"crypt,omitempty"`
}

// Transport 在 vmess/vless/trojan 里是对象（type/path/host），
// 在 mieru 里是字符串枚举（"TCP"/"UDP"）。用自定义编解码同时兼容两种形态，
// 避免为了一处差异引入第二套节点结构。
type Transport struct {
	Type string `json:"type,omitempty"`
	Path string `json:"path,omitempty"`
	Host string `json:"host,omitempty"`

	asString bool // true 表示按字符串编码（mieru）
}

// NewTransportString 构造 mieru 那种字符串形态的 transport。
func NewTransportString(s string) *Transport {
	return &Transport{Type: s, asString: true}
}

// NewTransport 构造对象形态的 transport。
func NewTransport(typ, path, host string) *Transport {
	return &Transport{Type: typ, Path: path, Host: host}
}

func (t *Transport) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		t.Type = s
		t.asString = true
		return nil
	}
	type plain Transport
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*t = Transport(p)
	t.asString = false
	return nil
}

func (t Transport) MarshalJSON() ([]byte, error) {
	if t.asString {
		return json.Marshal(t.Type)
	}
	type plain Transport
	return json.Marshal(plain(t))
}

type TLS struct {
	Enabled  bool     `json:"enabled"`
	SNI      string   `json:"sni,omitempty"`
	Insecure bool     `json:"insecure,omitempty"`
	ALPN     []string `json:"alpn,omitempty"`
}

// Node 是一个可连接的代理节点，落盘为 nodes/<protocol>/<id>.json。
// 所有协议字段放在同一个结构里，用 omitempty 控制输出，避免为九种协议各写一套类型。
type Node struct {
	ID        string   `json:"id"`
	Name      string   `json:"name,omitempty"`
	Protocol  string   `json:"protocol"`
	Server    string   `json:"server"`
	Entries   []string `json:"entries,omitempty"`
	Port      int      `json:"port"`
	UDP       bool     `json:"udp,omitempty"`
	Source    string   `json:"source"`
	Tags      []string `json:"tags,omitempty"`
	Enabled   *bool    `json:"enabled,omitempty"`
	CreatedAt string   `json:"created_at"`
	// 生命周期：alive（默认）/ orphan（采集中消失）
	Status   string `json:"status,omitempty"`
	LastSeen string `json:"last_seen,omitempty"`

	// shadowsocks
	Method   string  `json:"method,omitempty"`
	Password string  `json:"password,omitempty"`
	Plugin   *Plugin `json:"plugin,omitempty"`

	// shadowsocksr（ssr_ 前缀避免与 protocol/obfs 同名冲突）
	SSRProtocol      string `json:"ssr_protocol,omitempty"`
	SSRProtocolParam string `json:"ssr_protocol_param,omitempty"`
	SSRObfs          string `json:"ssr_obfs,omitempty"`
	SSRObfsParam     string `json:"ssr_obfs_param,omitempty"`

	// vmess / vless
	UUID      string     `json:"uuid,omitempty"`
	AlterID   int        `json:"alter_id,omitempty"`
	Security  string     `json:"security,omitempty"`
	Flow      string     `json:"flow,omitempty"`
	Transport *Transport `json:"transport,omitempty"`
	TLS       *TLS       `json:"tls,omitempty"`

	// trojan
	SNI      string   `json:"sni,omitempty"`
	Insecure bool     `json:"insecure,omitempty"`
	ALPN     []string `json:"alpn,omitempty"`

	// snell
	PSK      string `json:"psk,omitempty"`
	Version  int    `json:"version,omitempty"`
	Obfs     string `json:"obfs,omitempty"`
	ObfsHost string `json:"obfs_host,omitempty"`

	// mieru
	Username     string `json:"username,omitempty"`
	Multiplexing string `json:"multiplexing,omitempty"`

	// hysteria / hysteria2
	Auth     string `json:"auth,omitempty"`
	AuthStr  string `json:"auth_str,omitempty"`
	UpMbps   int    `json:"up_mbps,omitempty"`
	DownMbps int    `json:"down_mbps,omitempty"`
}

// IDFile 返回节点文件路径 nodes/<dir>/<id>.json 里的目录名。
func IDFile(protocol string) string {
	switch protocol {
	case ProtoSS:
		return "shadowsocks"
	case ProtoSSR:
		return "shadowsocksr"
	case ProtoHy:
		return "hysteria"
	case ProtoHy2:
		return "hysteria2"
	default:
		return protocol
	}
}

// idPrefix 是 4.5 里 id 的协议前缀。
func idPrefix(protocol string) string {
	switch protocol {
	case ProtoSS:
		return "ss"
	case ProtoSSR:
		return "ssr"
	case ProtoVMess:
		return "vmess"
	case ProtoVLESS:
		return "vless"
	case ProtoTrojan:
		return "trojan"
	case ProtoHy:
		return "hy"
	case ProtoHy2:
		return "hy2"
	case ProtoSnell:
		return "snell"
	case ProtoMieru:
		return "mieru"
	case ProtoSOCKS5:
		return "socks5"
	case ProtoHTTP:
		return "http"
	}
	return protocol
}

// credential 按 4.5 的表格拼出参与身份键的凭据部分。
func (n *Node) credential() string {
	switch n.Protocol {
	case ProtoSS:
		s := n.Method + "|" + n.Password
		if n.Plugin != nil {
			s += "|" + pluginSummary(n.Plugin)
		}
		return s
	case ProtoSSR:
		return strings.Join([]string{n.Method, n.Password, n.SSRProtocol, n.SSRProtocolParam, n.SSRObfs, n.SSRObfsParam}, "|")
	case ProtoVMess:
		return fmt.Sprintf("%s|%d", n.UUID, n.AlterID)
	case ProtoVLESS:
		return n.UUID + "|" + n.Flow
	case ProtoTrojan:
		return n.Password
	case ProtoSnell:
		return fmt.Sprintf("%s|%d", n.PSK, n.Version)
	case ProtoMieru:
		tr := ""
		if n.Transport != nil {
			tr = n.Transport.Type
		}
		return strings.Join([]string{n.Username, n.Password, tr, n.Multiplexing}, "|")
	case ProtoHy:
		return n.AuthStr
	case ProtoHy2:
		return n.Auth
	case ProtoSOCKS5, ProtoHTTP:
		return n.Username + "|" + n.Password
	}
	return ""
}

// pluginSummary 把插件参数压成一个稳定字符串；参数集合不同就视为不同节点。
func pluginSummary(p *Plugin) string {
	switch p.Name {
	case "obfs":
		return "obfs|" + p.Mode + "|" + p.Host
	case "v2ray-plugin":
		return fmt.Sprintf("v2ray-plugin|%s|%s|%s|%t", p.Mode, p.Host, p.Path, p.TLS)
	case "kcptun":
		return fmt.Sprintf("kcptun|%s|%d|%t|%t|%s", p.Key, p.MTU, p.TCP, p.NoComp, p.Crypt)
	}
	return p.Name
}

// IdentityKey 返回参与哈希的身份键：protocol|server|port|credential|transport|sni/host|path。
//
// server 必须参与：免费源里同一台服务商的多台机器常用完全相同的端口、密码、SNI，
// 只差一个 IP（hysteria2 集群尤其典型）。旧键刻意剔除 server 是为了合并"同一节点的
// 多个入口域名"（4.5），但代价是把一整个集群误判成一个节点——实测 9 个 hysteria2
// 只入库 1 个。多入口合并改由同一身份下的 entries 承担，不能再牺牲节点数。
func (n *Node) IdentityKey() string {
	transport, sni, path := "", n.SNI, ""
	if n.Transport != nil {
		transport = n.Transport.Type
		if n.Transport.Host != "" && sni == "" {
			sni = n.Transport.Host
		}
		path = n.Transport.Path
	}
	if sni == "" && n.TLS != nil {
		sni = n.TLS.SNI
	}
	return strings.Join([]string{
		n.Protocol,
		strings.ToLower(n.Server),
		fmt.Sprint(n.Port),
		n.credential(),
		transport,
		sni,
		path,
	}, "|")
}

// ComputeID 依据身份键写入 n.ID，形如 ss_0123456789abcdef。
func (n *Node) ComputeID() {
	sum := sha256.Sum256([]byte(n.IdentityKey()))
	n.ID = idPrefix(n.Protocol) + "_" + hex.EncodeToString(sum[:])[:16]
}

// Normalize 修正协议别名并补齐默认值，让不同方言解析出的节点可以直接比较。
func (n *Node) Normalize() {
	switch n.Protocol {
	case "ss":
		n.Protocol = ProtoSS
	case "ssr":
		n.Protocol = ProtoSSR
	case "hy", "hysteria1":
		n.Protocol = ProtoHy
	case "hy2":
		n.Protocol = ProtoHy2
	}
	if n.CreatedAt == "" {
		n.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if n.Security == "" && (n.Protocol == ProtoVMess || n.Protocol == ProtoVLESS) {
		n.Security = "auto"
	}
	if n.Transport != nil && n.Transport.Type == "" {
		n.Transport.Type = "tcp"
	}
}

// Validate 检查入库前必须成立的字段，返回的字符串直接写进跳过原因。
func (n *Node) Validate() error {
	if !Supported(n.Protocol) {
		return fmt.Errorf("unsupported_protocol")
	}
	if n.Server == "" {
		return fmt.Errorf("server 为空")
	}
	if n.Port < 1 || n.Port > 65535 {
		return fmt.Errorf("端口 %d 越界", n.Port)
	}
	if n.Source == "" {
		return fmt.Errorf("source 为空")
	}
	switch n.Protocol {
	case ProtoSS:
		if n.Method == "" || n.Password == "" {
			return fmt.Errorf("ss 缺 method/password")
		}
		if n.Plugin != nil && !supportedPlugin(n.Plugin.Name) {
			return fmt.Errorf("unsupported_plugin")
		}
	case ProtoSSR:
		if n.Method == "" || n.Password == "" {
			return fmt.Errorf("ssr 缺 method/password")
		}
	case ProtoVMess, ProtoVLESS:
		if n.UUID == "" {
			return fmt.Errorf("%s 缺 uuid", n.Protocol)
		}
		if t := transportType(n); t != "tcp" && t != "ws" {
			return fmt.Errorf("unsupported_field")
		}
	case ProtoTrojan:
		if n.Password == "" {
			return fmt.Errorf("trojan 缺 password")
		}
	case ProtoSnell:
		if n.PSK == "" {
			return fmt.Errorf("snell 缺 psk")
		}
	case ProtoMieru:
		if n.Username == "" || n.Password == "" {
			return fmt.Errorf("mieru 缺 username/password")
		}
	case ProtoHy:
		if n.AuthStr == "" {
			return fmt.Errorf("hysteria 缺 auth_str")
		}
	case ProtoHy2:
		if n.Auth == "" {
			return fmt.Errorf("hysteria2 缺 auth")
		}
	}
	return nil
}

func transportType(n *Node) string {
	if n.Transport == nil || n.Transport.Type == "" {
		return "tcp"
	}
	return n.Transport.Type
}

func supportedPlugin(name string) bool {
	switch name {
	case "obfs", "v2ray-plugin", "kcptun":
		return true
	}
	return false
}

// Supported 判断协议是否在 4.3 白名单内。
func Supported(protocol string) bool {
	switch protocol {
	case ProtoSS, ProtoSSR, ProtoVMess, ProtoVLESS, ProtoTrojan,
		ProtoHy, ProtoHy2, ProtoSnell, ProtoMieru, ProtoSOCKS5, ProtoHTTP:
		return true
	}
	return false
}

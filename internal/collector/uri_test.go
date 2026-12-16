package collector

import (
	"encoding/base64"
	"fmt"
	"testing"

	"github.com/FanchangWang/seno/internal/model"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestParseURIs(t *testing.T) {
	cases := []struct {
		line     string
		protocol string
		server   string
		port     int
		check    func(*model.Node) error
	}{
		{
			line:     "ss://" + b64("chacha20-ietf-poly1305:pw") + "@1.2.3.4:443#name",
			protocol: model.ProtoSS, server: "1.2.3.4", port: 443,
		},
		{
			// SIP002：整体 base64
			line:     "ss://" + b64("aes-256-gcm:pw@5.6.7.8:8443"),
			protocol: model.ProtoSS, server: "5.6.7.8", port: 8443,
		},
		{
			line:     "ssr://" + b64URL("9.9.9.9:11421:auth_aes128_sha1:chacha20-ietf:"+b64URL("tls1.2_ticket_auth")+":"+b64URL("pw")+"/?protoparam="+b64URL("1:a")),
			protocol: model.ProtoSSR, server: "9.9.9.9", port: 11421,
			check: func(n *model.Node) error {
				if n.SSRProtocol != "auth_aes128_sha1" || n.SSRProtocolParam != "1:a" {
					return fmt.Errorf("ssr 字段错误: %+v", n)
				}
				return nil
			},
		},
		{
			line:     "vmess://" + b64(`{"ps":"v","add":"1.1.1.1","port":"2086","id":"uu","aid":"0","net":"ws","host":"h","path":"/p","tls":"tls"}`),
			protocol: model.ProtoVMess, server: "1.1.1.1", port: 2086,
			check: func(n *model.Node) error {
				if n.Transport == nil || n.Transport.Type != "ws" || n.Transport.Host != "h" {
					return fmt.Errorf("vmess 传输错误: %+v", n.Transport)
				}
				if n.TLS == nil || !n.TLS.Enabled {
					return fmt.Errorf("vmess TLS 未开启")
				}
				return nil
			},
		},
		{
			line:     "vless://uuid-1@2.2.2.2:443?type=ws&path=%2Fws&host=h.com&security=tls&sni=s.com#v",
			protocol: model.ProtoVLESS, server: "2.2.2.2", port: 443,
			check: func(n *model.Node) error {
				if n.TLS == nil || n.TLS.SNI != "s.com" {
					return fmt.Errorf("vless sni 错误: %+v", n.TLS)
				}
				return nil
			},
		},
		{
			line:     "trojan://tp@3.3.3.3:443?sni=s.com&allowInsecure=1#t",
			protocol: model.ProtoTrojan, server: "3.3.3.3", port: 443,
			check: func(n *model.Node) error {
				if !n.Insecure || n.SNI != "s.com" {
					return fmt.Errorf("trojan tls 错误: %+v", n)
				}
				return nil
			},
		},
		{
			line:     "hysteria2://auth@4.4.4.4:22000?sni=apple.com&insecure=1&obfs-password=ob#h",
			protocol: model.ProtoHy2, server: "4.4.4.4", port: 22000,
			check: func(n *model.Node) error {
				if n.Auth != "auth" || n.Obfs != "ob" || !n.Insecure {
					return fmt.Errorf("hy2 字段错误: %+v", n)
				}
				return nil
			},
		},
	}
	for _, c := range cases {
		n, reason, err := ParseURI(c.line, "raw")
		if err != nil {
			t.Errorf("%s: 解析失败 %v (%s)", c.protocol, err, reason)
			continue
		}
		if n.Protocol != c.protocol || n.Server != c.server || n.Port != c.port {
			t.Errorf("%s: 得到 %s %s:%d", c.protocol, n.Protocol, n.Server, n.Port)
			continue
		}
		if n.ID == "" {
			t.Errorf("%s: ID 为空", c.protocol)
		}
		if c.check != nil {
			if err := c.check(n); err != nil {
				t.Error(err)
			}
		}
	}
}

func TestParseURIRejectsUnsupported(t *testing.T) {
	for _, line := range []string{
		"tuic://x@1.1.1.1:443",
		"wireguard://...",
		"vless://u@1.1.1.1:443?security=reality&type=tcp",
		"vless://u@1.1.1.1:443?type=grpc",
		"garbage-line",
	} {
		if _, _, err := ParseURI(line, "raw"); err == nil {
			t.Errorf("%q 应被拒绝", line)
		}
	}
}

func b64URL(s string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(s))
}

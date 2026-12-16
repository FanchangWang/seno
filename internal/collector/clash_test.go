package collector

import (
	"testing"

	"github.com/FanchangWang/seno/internal/model"
)

const clashSample = `
port: 7890
mixed-port: 7890
proxies:
  - {name: ss1, type: ss, server: 1.2.3.4, port: 443, cipher: chacha20-ietf-poly1305, password: p1, udp: true}
  - {name: ss-obfs, type: ss, server: 2.2.3.4, port: 8443, cipher: aes-256-gcm, password: p2,
     plugin: obfs, plugin-opts: {mode: http, host: bing.com}}
  - {name: ss-kcp, type: ss, server: 3.2.3.4, port: 8443, cipher: aes-128-gcm, password: p3,
     plugin: kcptun, plugin-opts: {key: secret, mtu: 1350, crypt: aes}}
  - {name: ss-badplugin, type: ss, server: 4.2.3.4, port: 8443, cipher: aes-128-gcm, password: p4,
     plugin: v2ray-plugin-x, plugin-opts: {mode: websocket}}
  - {name: vm, type: vmess, server: 5.2.3.4, port: 2086, uuid: 11111111-2222-3333-4444-555555555555,
     alterId: 0, cipher: auto, network: ws, ws-opts: {path: /ws, headers: {Host: h.example.com}},
     tls: true, servername: t.example.com, skip-cert-verify: true}
  - {name: vl, type: vless, server: 6.2.3.4, port: 443, uuid: 66666666-2222-3333-4444-555555555555,
     network: ws, ws-opts: {path: /v}, tls: true, sni: v.example.com}
  - {name: tr, type: trojan, server: 7.2.3.4, port: 443, password: tp, sni: t.example.com}
  - {name: hy2, type: hysteria2, server: 8.2.3.4, port: 22000, password: hp, sni: apple.com,
     up: "11 Mbps", down: "55 Mbps", skip-cert-verify: true}
  - {name: sn, type: snell, server: 9.2.3.4, port: 443, psk: pp, version: 3}
  - {name: tuic, type: tuic, server: 10.2.3.4, port: 443, uuid: x, password: y}
  - {name: re, type: vless, server: 11.2.3.4, port: 443, uuid: z, reality-opts: {public-key: k}}
  - {name: grpc, type: vmess, server: 12.2.3.4, port: 443, uuid: z, network: grpc}
proxy-groups:
  - {name: PROXY, type: select, proxies: [ss1]}
rules:
  - MATCH,PROXY
`

func TestParseClash(t *testing.T) {
	nodes, skipped, dropped, err := ParseClash([]byte(clashSample), "test")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, n := range nodes {
		got[n.Name] = true
	}
	want := []string{"ss1", "ss-obfs", "ss-kcp", "vm", "vl", "tr", "hy2", "sn"}
	for _, w := range want {
		if !got[w] {
			t.Errorf("缺少节点 %s", w)
		}
	}
	for _, bad := range []string{"ss-badplugin", "tuic", "re", "grpc"} {
		if got[bad] {
			t.Errorf("不该入库: %s", bad)
		}
	}
	if skipped[SkipProtocol] != 1 {
		t.Errorf("unsupported_protocol=%d, 期望 1(tuic)", skipped[SkipProtocol])
	}
	if skipped[SkipPlugin] != 1 {
		t.Errorf("unsupported_plugin=%d, 期望 1", skipped[SkipPlugin])
	}
	if skipped[SkipField] < 2 {
		t.Errorf("unsupported_field=%d, 期望至少 2", skipped[SkipField])
	}
	// proxy-groups / rules / port 等顶层键必须被计入丢弃。
	if len(dropped) == 0 {
		t.Error("没有记录被丢弃的顶层键")
	}

	// hysteria2 的 "11 Mbps" 要转成整数 11。
	for _, n := range nodes {
		if n.Name == "hy2" {
			if n.UpMbps != 11 || n.DownMbps != 55 {
				t.Errorf("hy2 速率解析错误: up=%d down=%d", n.UpMbps, n.DownMbps)
			}
			if !n.Insecure {
				t.Error("hy2 skip-cert-verify 未生效")
			}
		}
		if n.Name == "ss-kcp" && (n.Plugin == nil || n.Plugin.MTU != 1350) {
			t.Errorf("kcptun 插件参数丢失: %+v", n.Plugin)
		}
		if n.Name == "vm" && (n.Transport == nil || n.Transport.Host != "h.example.com") {
			t.Errorf("ws Host 丢失: %+v", n.Transport)
		}
	}
}

// 身份键必须带 server：免费源里同一套密码/端口/SNI 的多台机器只差 IP，
// 剔除 server 会把整个集群压成一个节点（实测 9 个 hy2 只剩 1 个）。
func TestIdentityIncludesServer(t *testing.T) {
	a := model.Node{Protocol: model.ProtoSS, Server: "a.com", Port: 443, Method: "aes-256-gcm", Password: "p", Source: "x"}
	b := a
	b.Server = "b.com"
	a.Normalize()
	b.Normalize()
	a.ComputeID()
	b.ComputeID()
	if a.ID == b.ID {
		t.Fatalf("不同入口域名应得到不同 ID: %s", a.ID)
	}
	// 同一入口、仅展示名不同，仍应合并成一个节点。
	c := a
	c.Name = "另一个名字"
	c.ComputeID()
	if c.ID != a.ID {
		t.Fatalf("同一入口改名不应产生新 ID: %s vs %s", a.ID, c.ID)
	}
	d := a
	d.Port = 8443
	d.ComputeID()
	if d.ID == a.ID {
		t.Fatal("端口不同应产生不同 ID")
	}
}

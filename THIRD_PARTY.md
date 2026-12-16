# 第三方代码来源

本项目以 GPL-3.0 分发。以下代码为直接移植或依赖，按各自许可证使用，改动范围一并说明。

## 移植的源码

### MetaCubeX/mihomo（GPL-3.0）

参考版本：`Meta` 分支源码包（上游解压后只在本地作移植参考，不做为子模块或 vendor 引入，仓库中不含其源码）。

| 本项目路径 | 上游路径 | 说明 |
|---|---|---|
| `internal/outbound/hy1/**` | `transport/hysteria/**` | hysteria v1 客户端（quic 传输、brutal 拥塞、obfs、pmtud）。已去掉 faketcp/wechat 传输，quic 依赖换成 `apernet/quic-go` |
| `internal/outbound/snell/**` | `transport/snell/**` | Snell v1–v6 记录层（AEAD 流、v4 记录层、v6 shaped profile）。去掉 UDP、连接池（reuse）与 userKey 之外的客户端逻辑 |
| `internal/outbound/ssr/**` | `transport/ssr/**`、`transport/shadowsocks/shadowstream/**` | SSR 的 obfs / protocol 插件与流加密。`common/pool`、`log`、`ntp`、`randv2`、`common/net` 换成 `internal/outbound/ssr/compat` 下的最小实现；UDP 路径保留接口但第一版不调用 |

### 依赖的库

| 模块 | 许可证 | 用途 |
|---|---|---|
| `github.com/enfein/mieru/v3` | GPL-3.0 | mieru 客户端 SDK（`internal/outbound/mieru.go`） |
| `github.com/metacubex/chacha` | MIT | SSR 的 ChaCha20（8 字节 nonce）变体 |
| `github.com/apernet/hysteria/core/v2` | MIT | hysteria2 客户端 |
| `github.com/apernet/quic-go` | MIT | hysteria v1 的 QUIC 传输 |
| `golang.org/x/crypto` | BSD-3-Clause | AEAD、argon2、blake2b |
| `modernc.org/sqlite` | BSD-3-Clause | 纯 Go SQLite |

## 协议实现的验证状态

| 协议 | 对照实现 | 状态 |
|---|---|---|
| shadowsocks | go-shadowsocks2 | 已互通 |
| vmess / vless / trojan | v2fly v2ray-core 5.53 | 已互通 |
| hysteria2 | apernet hysteria 2.14 | 已互通 |
| snell v4 | missuo/opensnell v1.0.4 | 已互通 |
| snell v1–v3、v6 | 无可用官方服务端 | 仅单测，待真实节点 |
| hysteria v1 | 无可用官方二进制 | 仅编译，待真实节点 |
| shadowsocksr（origin + plain） | 本地最小服务端（同源） | 已跑通，非官方互通 |
| shadowsocksr（其余 obfs/protocol 插件） | 无可用服务端 | 待真实节点 |
| mieru | 官方 SDK 服务端未能本地起通 | 仅配置校验通过，待真实节点 |

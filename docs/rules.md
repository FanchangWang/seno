# 分流规则、探测目标与节点来源

Seno 没有"策略组"这种东西。一条连接走哪个节点，由它**能不能通过某个检测条件**决定：
规则只负责把域名/地址归到一个**探测目标**，目标里存的是"实测通过它那套检查、并按速度排好序"的节点集合。

## 1. 三份文件的关系

```text
rules/rules.yaml        规则：域名/IP → direct | proxy | target:<name>
rules/targets.yaml      目标：一套检查链（状态码 / 正文 / 地区）+ 吞吐尺子
sources/sources.yaml    节点来源：订阅地址、本地手动节点、拉取周期
```

三份都由 Web UI（分流规则 / 探测目标 / 节点来源）维护，接口会校验"规则里引用的目标必须存在"。想手改 YAML 也可以，写完跑 `seno config check` 再启动。

## 2. 规则

```yaml
rules:
  - { name: github, match: { type: geosite, value: [github, github-copilot] }, action: github, group: top }
  - { name: cn-site, match: { type: geosite, value: cn }, action: direct }
  - { name: final,   match: { type: final }, action: proxy }
```

| 字段 | 取值 |
|---|---|
| `name` | 规则名，不能重复；UI 里显示的就是它 |
| `match.type` | `geosite` / `geoip` / `domain` / `domain_list` / `ip_cidr` / `final` |
| `match.value` | geosite/geoip 写分类名（可写数组）；`domain` 单个域名（含子域）；`domain_list` 内联域名数组；`ip_cidr` CIDR 数组；`final` 不带值 |
| `match.resolve` | 只对 `geoip` / `ip_cidr` 有效。`true` = 目标是域名时允许先解析再匹配；`false`（默认）= 只匹配真实 IP |
| `action` | `direct` 直连 / `proxy` 用 `default` 目标的通过集合 / `target:<name>` 用指定目标 |
| `group` | `top` = 页面上的「先生效」；空 = 「后生效」。空值不写进文件 |

**顺序即优先级**，第一条匹配生效。落盘顺序固定归位为：系统私网（`private`、`private-ip`）→ `group: top` → 其余 → `final`。所以文件顺序就是页面顺序，手改也不会把优先级弄乱。

**两处硬边界**：`private` / `private-ip` 不可改不可删不可移；`final` 固定最后，能改动作、不能删不能移。其余规则（包括出厂预置的七条国内直连 / 非国内代理基线）都是普通规则：可改、可删、可挪到「先生效」，程序不会把它们补回来。

**两条顺序禁忌**：`geosite:geolocation-!cn` 要排在需要 `resolve` 的 `geoip` 规则之前（否则每个非国内域名先解析一次）；`final` 永远最后。

出厂规则集见 [`internal/assets/templates/rules/rules.yaml`](../internal/assets/templates/rules/rules.yaml)——只在你把规则删空时才会重新铺一遍。

## 3. 探测目标

一个目标 = 一套判定 + 一把吞吐尺子。判定只有三种检查：

| `checks.type` | 参数 | 含义 |
|---|---|---|
| `status` | `value: "200"` / `"2xx"` | 期望状态码，也可写在顶层 `expect_status` |
| `body` | `value`、可选 `not: true`、`label` | 正文必须包含（或必须不含）某段文字 |
| `region` | `source: cf-trace` / `gemini-rpc`、`allow: [US, JP, ...]` | 出口地区白名单 |

```yaml
- name: github
  url: https://github.com/
  expect_status: "2xx"
  follow_redirect: true
  download_url: https://codeload.github.com/git/git/tar.gz/refs/heads/master
  download_bytes: 4194304      # 只读这么多字节，用耗时算吞吐
  timeout: 30s
  interval: 2h
  budget: 12                   # 每轮最多测几条路径
  min_healthy: 5               # 够几条通过就停
```

| 字段 | 说明 |
|---|---|
| `name` | 目标名；规则里 `target:<name>` 引用它，`default` 是内置的存活基线 |
| `url` / `fallback` | 判定用的 URL，`fallback` 里的地址在首个失败时依次尝试 |
| `checks` | 检查链，全部通过才算这条路径通过 |
| `expect_status` / `follow_redirect` | 状态码与是否跟随跳转 |
| `download_url` / `download_bytes` | 吞吐尺子；有它时用吞吐排序，没有就用 TTFB |
| `interval` | 该目标的探测周期；`default` 目标恒定用 `probe.default_interval` |
| `budget` / `min_healthy` | 单轮最多测几条、够几条就停 |
| `timeout` | 单条路径超时，省略用 `probe.timeout` |

`default` 是内置存活基线（`https://www.google.com/generate_204`，失败再试 gstatic 与 Cloudflare 的 204），节点列表只显示通过它的节点。加一个站点不用改代码：新建一个目标 + 一条引用它的 `target:` 规则即可。

探测目标只回答"到某个站点这条路径通不通、多快"，不管域名归谁；某个域名走哪个目标，一律由分流规则的 `match` 决定。两者不重叠，改一处不会悄悄影响另一处。

出厂目标（GitHub / Gemini / X 看图 / X 视频 / YouTube / Telegram / ChatGPT）见 [`internal/assets/templates/rules/targets.yaml`](../internal/assets/templates/rules/targets.yaml)。

## 4. 节点来源

```yaml
sources:
  - id: my-subscription
    type: raw                  # raw | archive | subscription | local
    url: https://example.com/subscribe
    interval: 6h
    enabled: true
    on_missing: keep           # 拉取失败时保留旧节点（keep）还是清掉（prune）
    direct: false              # true = 绕过内置代理直连；不写或 false = 按内置规则分流
```

`direct` 不是"直连还是代理"的开关：它只决定这条来源用不用内置代理规则。不勾选时和这台机器上其它流量一个口径——规则判直连的就直连，判代理的才代理。

| `type` | 用途 |
|---|---|
| `raw` | 一份 Clash/mihomo YAML 或一行一条 URI 的列表，两种都吃 |
| `archive` | 一个 zip/tar 包，用 `path` 限定采集目录 |
| `subscription` | 带客户端信息的订阅（User-Agent 按来源配置） |
| `local` | 本地文件，手动节点的默认载体（`sources/manual.txt`） |

支持的协议：shadowsocks / SSR / vmess / vless / trojan / hysteria / hysteria2 / snell / mieru / socks5 / http。解析出的节点按身份键去重后进池，池只存"有什么"，探测结论单独存。

Web UI 的「节点来源」页可以直接加订阅、贴手动节点，保存前会先解析一遍——一条都解析不出来会拒绝保存，免得把池里的旧节点误清。

## 5. 探测与选路的闭环

1. 存活层：`default` 目标跑一轮，通过的节点才进候选。
2. 目标层：每个目标的候选来自存活层，先测上一轮通过的路径，够 `min_healthy` 就停。
3. 选路：只按速度排序（有吞吐用吞吐，否则 TTFB）。同一注册域名 60 秒内粘在同一节点上，不同域名尽量分散，且只在前 5 名里挑。
4. 节点被某一轮探测剔除时，挂在上面的域名绑定自动释放。

所有检测（存活层、订阅拉取、目标探测）排在**同一条串行队列**里，顺序是存活层 → 订阅源 → 业务目标；周期从上一轮结束算（fixed delay），正在承载流量时整轮推迟。
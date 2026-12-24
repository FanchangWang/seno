# Seno 架构说明

面向接手维护的人（和 AI）：这个仓库里什么东西在哪里、启动时按什么顺序装配、一次连接是怎么被送到节点上的、发布一个版本要动哪几处。

配套阅读：[README](../README.md) 讲怎么装怎么用，[配置说明](configuration.md) 讲每个字段，[规则说明](rules.md) 讲分流怎么写，[AGENTS.md](../AGENTS.md) 讲开发约定。

## 1. 仓库结构

```text
seno/
├── cmd/seno/main.go          命令入口：子命令分发、默认配置路径、GC 基线
├── config/
│   └── config.example.yaml   配置样例（真实 config.yaml 与运行期文件不入库）
├── docs/
│   ├── architecture.md       本文：结构、启动顺序、连接路径
│   ├── configuration.md      配置字段参考
│   ├── rules.md              分流规则 / 探测目标 / 节点来源的写法
│   └── CHANGELOG.md          对外可见的能力变化
├── internal/                 全部业务代码（见下节）
├── scripts/
│   ├── build.ps1             Windows 下构建（win / armv7 / arm64 / amd64 / all）
│   ├── build.sh              Linux、macOS 下构建
│   └── install.sh            安装 / 升级 / 卸载三合一，单文件自包含（也随 release 发布）
├── go.mod / go.sum
├── README.md                 使用文档
├── AGENTS.md                 给接手开发的人 / AI 的工程约定
├── THIRD_PARTY.md            移植代码来源与提交号
└── LICENSE                   GPL-3.0
```

构建产物落 `dist/`，运行期数据落安装目录的 `config/`（`data`、`logs`、`rules`、`sources`），两者都不进仓库。

## 2. 包职责

| 包 | 职责 | 关键约束 |
|---|---|---|
| `cmd/seno` | 子命令：`serve`（默认）/`collect`/`import`/`geo`/`prune`/`version` | 只做参数解析与退出码，业务在 `internal/app` |
| `internal/app` | 装配：配置、日志、库、节点池、拨号、入站、调度、API、TUN、内存看门狗 | 启动顺序见第 3 节；这里不做协议细节 |
| `internal/config` | 配置结构与校验（未知字段报错）、路径推导（`config/` 为根） | 路径一律从配置文件位置推导，不依赖 cwd |
| `internal/version` | 版本号唯一来源 + 对外 User-Agent | 发版只改这一处，或 `-ldflags -X` 覆盖 |
| `internal/model` | 节点模型、协议常量、身份键 | 不含 IO |
| `internal/collector` | 订阅内容解析：clash / base64 / raw URI / JSON 多方言 | 只解析不落库 |
| `internal/source` | 订阅源管理：拉取、解压、状态记录、手动刷新 | 走 `fetchx`，受 GitHub 镜像配置影响 |
| `internal/fetchx` | HTTP 抓取与镜像改写 | 统一 UA、超时、体积上限 |
| `internal/pool` | 节点池：去重、合并、启用状态、orphan 生命周期 | 结论与节点分离，池只存"有什么" |
| `internal/store` | SQLite：节点、探测结论、事件、保留期清理 | 纯 Go 驱动（modernc），无 cgo |
| `internal/rule` | 规则引擎、目标定义、规则集、geo 数据下载 | 保存时校验"动作指向的目标必须存在" |
| `internal/probe` | 探测：204 存活层、目标层检查链、结果表、调度注册 | 候选来自存活层；够用即跳过 |
| `internal/sched` | 通用串行队列：优先级、fixed delay、手动插队、时间轴记录 | 全系统只有这一条队列 |
| `internal/runtime` | 选路执行：域名决策、节点挑选（速度/粘性/分散）、连接表、流量采样 | 绑定 60 秒空闲释放 |
| `internal/inbound` | mixed 端口：HTTP + SOCKS5 同端口 | 连接数上限、握手超时 |
| `internal/outbound` | 各协议出站与 socks5 / http 上游（直连不在这里，走 `netx`） | 移植 mihomo 的部分见 `THIRD_PARTY.md` |
| `internal/netx` | 直连拨号与 `ip rule` 绕过（避免自己吞自己） | 仅 Linux 有实质行为 |
| `internal/dnsx` | DNS 服务与 fake-ip | 上游走直连 mark |
| `internal/tun` | TUN 设备（gvisor 栈） | 仅 Linux；Windows 构建不含 |
| `internal/api` | HTTP API、token 鉴权、同源校验、SPA 挂载 | 写请求必须过 Origin 校验 |
| `internal/assets` | 首次启动铺到 `config/` 的模板（`templates/rules`、`templates/sources`） | `go:embed`，只在缺失时写入，不覆盖用户改过的文件 |
| `internal/webui` | 内嵌前端（`go:embed`），ETag + 404 语义 | 前端零依赖、无构建步骤 |
| `internal/logx` | 结构化日志与轮转 | 访问日志可关 |
| `internal/memguard` | 内存看门狗：软阈值暂停探测、硬阈值退出交给 systemd | 阈值来自环境变量 |

## 3. 启动顺序（`internal/app.Run`）

启动分两段：**没有配置时只开一个面板端口**，**配置齐了才开代理**。中间不存在"代理先占了端口、配置还没落地"的状态。

整个进程只有一个 Web UI 服务（`internal/app/websrv.go` 的 `webService`），引导页、启动进度页、正式 API 都是它的 handler，换页面只换 handler、不动监听；只有面板端口变了才重启这个服务。代理、DNS、TUN 跟它互不相关。

### 3.1 引导段（配置文件不存在）

1. 只在 `127.0.0.1:9090`（或被 `-api` 指定的地址）上监听，交给 `webService`（`setup.go`）：`/` 是引导页，`/api/setup` 收表单，`/api/setup/state` 回预下载进度与端口占位情况，`/api/setup/portcheck` 给第 1 步做端口预检。除此之外**不监听任何端口**——混合端口、DNS、TUN 一概不动。
2. 同时后台预下载 geo（`geowarm.go`）：内置几个加速源 + 直连先测速再下，只在这一次用，写盘之后一律走用户配置。
3. 引导页打开时会探测出厂默认端口（混合 7890），绑不上就把输入框换成可用的端口并写明原因（Windows 上 7890 常落在系统保留段）；面板端口默认显示**当前实际监听的那个端口**，不写死 9090——用 `-api` 换端口进来时，显示 9090 会让人以为保存后要跳端口。
4. 第 1 步点"下一步"就先 POST `/api/setup/portcheck` 试绑两个端口（试完立刻释放，不占用），失败就把错误挂在对应字段下面且不跳步；最后一步提交时后端再校验一次，防止中途被别的程序抢占。

### 3.2 交接段（提交表单）

4. 校验字段 → 试绑混合/面板端口（绑不上当场 400，不写盘）→ 写 `config.yaml` → 铺 `rules/`、`sources/` 模板并落实节点来源选择；服务分流一步会按勾选删掉未选中的出厂 target 及其配套规则（`default`、私网、国内基线和 `final` 始终保留），全选时不重写模板。到这一步为止没有任何代理监听。
5. 面板端口变了：**先把新端口绑好**（旧的还在服务），响应体里带新地址，前端 `location.replace` 过去；新监听已经就绪，所以"提交完到新页面打开"之间没有连不上的空窗。响应发出去之后才关旧监听——在响应里直接关会把这次提交掐断。
6. 端口号没变、只是从回环放到 `0.0.0.0`：必须先把旧监听放掉才能绑新的，所以这一步放在响应写完之后做；页面不跳转，留在原地址，由启动进度页接着轮询。

### 3.3 主启动段

7. `openRuntime`：读配置、建日志、开 SQLite、装节点池。
8. 命令行只覆盖 Web UI 监听（`-api`）；混合端口、DNS、token 一律以配置文件为准。
9. 平台适配（`host.go`）：TUN 由 `tun.Supported()` 决定能不能起，当前平台不支持就按关闭启动、配置里的开关原样保留，并记一条横幅。**端口不做兜底**：配置里写哪个就用哪个，绑不上直接启动失败并报出原因，不自动换端口。
10. TUN 开启且未配 `dns.listen` → 用本机出口 IP:53。
11. geo 数据缺失 → 先补（否则 geosite/geoip 规则全不匹配，国内站点会被扔进代理）。**这一段的等待由进度页实时回报**，页面能看到卡在哪。
12. 直连 bypass + dialer（`netx`）。
13. `newProxyServer`：建入站监听、规则引擎、探测调度器、DNS 服务。**代理从这一步才开始监听。**
14. TUN 启动（若启用），把 TCP/UDP 交给同一个 dial 函数。
15. 信号、保留期清理循环、订阅源管理器、探测剔除回调（剔除 → 释放域名绑定）。
16. 装配 `api.Deps`（这是 API 与运行时的唯一连接点，加能力就往这里加字段）。
17. 面板端口换 handler：进度页 → 正式 API，同一个监听不中断；并发启动入站 `Serve`、DNS `Serve`；恢复历史探测结论、预热入队、调度器 `Start`、内存看门狗。面板真正可用后，进度页自动跳到概览。

### 3.4 面板端口变更（运行期）

设置页保存 `listen.api` 不再需要"重启核心"：`hot.apply` 只重启 `webService`（关旧监听、绑新端口、换回 API handler），代理连接一条都不断。新端口绑不上就留在原端口继续服务，并记一条横幅说明。

### 3.5 失败时

任何一步 `return err` 都会进 `boot.fail`：进度页把**卡住的那一行标红并写清原因**（比如 `监听 127.0.0.1:7890 失败: bind: ...`），底部同时给一行红字；进度页多留 8 秒让页面读到，然后进程退出。不会出现"页面只显示连不上、原因只在终端里"。

### 3.6 进度状态

`internal/app/boot.go` 维护 9 个阶段：`config / check / runtime / geo / proxy / pool / api / dns / ready`，每项状态为 `pending / run / ok / warn / fail / skip`，带耗时。进度 handler（`bootStatusHandler`）和正式 API 的 `/api/setup/state` 回的是同一份快照，前端只认这份状态，不做本地猜测。

### 3.7 规则位置（先生效 / 后生效）

规则的真相只有一条：`rules/rules.yaml` 里的数组顺序即优先级。`group: top` 只是让人不必手动拖到最前面，落点是固定的四段：

```
系统（geosite/geoip private，不可改不可删） → group: top → 其余 → final（固定最后）
```

`rule.RulesFile.Normalize()` 负责稳定归位，调用点有两个：

- `LoadRules`：读盘即归位，运行时、校验、热更新看到的顺序一致；手改 YAML 把 `final` 写到中间也不会把优先级搞乱。
- `SaveRules`：`PUT /api/rules` 校验通过后按归位顺序落盘，所以**文件顺序 = 页面顺序**。

`group` 只接受 `top` 或空，且系统规则与 `final` 不允许带 `group`——它们是固定边界，写错在保存时就报错。

`pool` 这一行是"节点池初始化"（`waitNodePool`）：等订阅源至少拉过一遍、池子里有节点、**第一轮探测有结论**，三件事齐了才把 `就绪` 打成 ok、前端才跳转。为什么不让面板先放行：探测没跑完时节点可用性、选路、目标页全是空的，进去了也什么都干不了。

这一行不写"正在初始化"这种空话，而是写现在真正挡路的东西，每 500ms 刷一次：

- 来源没拉完：`拉取来源 1/3`（顺便报已有的节点数）；
- 在探测：`第 N 轮探测 9/16 · 可用 4`——探测是周期任务，`Done/Total` 每轮从零开始，所以带轮次，避免数字看起来倒退；
- 都跑完了：`路径 16 · 可用 9`（取上一轮落库的结论，不会随新一轮开始而清零）。

进度行右侧对"进行中"的行显示**实时已用秒数**（`boot.set` 只在第一次进 run 时记开始时间），底部只点名"正在等「节点池初始化」跑完"，不重复细节。

只有两种例外会提前放行，因为再等也没用：一条来源都没配（要进面板去加）、来源都跑完还是一节点没有。硬上限 10 分钟，超了记一条 warn 日志并放行。

geo 那一行同理：缺失时按秒报「源 · 已下/总量 · 速度 · 还剩多久」，速度取 5 秒滑动平均（两个文件并发下，单看一秒会掉到 0，像卡死）；30 秒一个字节没涨就换下一个候选源（配置前缀 → 内置加速源 → 直连），总上限 4 分钟。geoip 默认取只含 `cn` / `private` 的精简包（约 290 KB），完整包 23 MB 在加速源上要三分钟，启动页等不起；规则里写了精简包没有的 geoip 分类时，这一行会直接点名缺哪个，而不是让规则安静地不命中。

`warming`（还没 ready 或还在预热）期间，页面告警不说话：池子空、目标全失败都是过程状态，不是用户配错了。

## 4. 一次连接怎么走

```text
客户端 → inbound(mixed) → runtime.Dial(ctx, host:port)
                              │
                              ├─ rule.Engine.Decision(host)
                              │     直连 → netx 直连拨号（带 SO_MARK）
                              │     proxy → target:default
                              │     target:xxx → target:xxx
                              │
                              ├─ probe 结论表（该 target 上通过的节点，按速度排序）
                              │     粘性：同注册域名 60 秒内仍用同一节点
                              │     分散：不同注册域名尽量落到不同节点
                              │
                              └─ outbound 协议拨号（ss/vmess/vless/trojan/hy2/snell/mieru...）
                                     ↓
                              连接表 + 选路记录 + 流量采样（Web UI 的实时数据）
```

探测侧的闭环：`sched` 到点 → `probe` 跑一轮（先 204 存活层，再业务目标层）→ 结论写内存表与 SQLite → 被剔除的节点触发 `SetOnDrop` → 释放挂在上面的域名绑定。

## 5. 版本与发布

版本号只存在于 `internal/version.Version`，默认 `v0.3.1`；`app.Version` 是它的别名，`api.Deps.Version` 再传给面板。对外 User-Agent、`seno version`、启动日志都从这里取。

发布流程：

1. 确认 `go build ./...`、`go vet ./...`、`go test ./internal/... -count=1` 全绿，`gofmt -l cmd internal` 无输出。
2. `git tag vX.Y.Z` 并推 tag——`.github/workflows/release.yml` 负责跑单测、四平台构建、发布 release（含二进制、`sha256sums.txt`、`install.sh`）。
3. 需要手工验产物时：`./scripts/build.sh all`（或 `.\scripts\build.ps1 all`），产物在 `dist/`；`sudo sh scripts/install.sh -b dist/seno-linux-armv7` 装到设备上。

## 6. 仓库约定

- **换行一律 LF**，`.gitattributes` 强制；只有 `*.bat/*.cmd` 保留 CRLF。
- **文档**：`README.md` 只讲安装与使用，`docs/configuration.md` 是字段参考，`docs/rules.md` 是规则/目标/来源的写法，`docs/architecture.md`（本文）是结构说明，`AGENTS.md` 是开发约定。改行为要同步改文档。
- **开发记录**：不维护过程文档。能力变化写 `docs/CHANGELOG.md`（只写对外可见的行为），更细的推理留在提交信息与代码注释里。
- **提交**：一件事一个提交，提交信息用中文，说清"为什么"而不只是"改了什么"。
- **破坏性变更**：项目未对外承诺兼容，旧配置可以直接删；但要在提交信息里写清影响面。

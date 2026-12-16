# AGENTS.md

给接手这个仓库的人（和 AI）的工程约定。使用与配置看 [README](README.md)，结构看 [docs/architecture.md](docs/architecture.md)。

## 1. 环境与常用命令

Go 1.22+，不需要 cgo（SQLite 用 `modernc.org/sqlite`）。TUN 的协议栈是 `-tags with_gvisor` 编进去的，**所有构建都必须带这个 tag**，脚本已经带好。

```sh
./scripts/build.sh all           # linux/amd64 + linux/armv7 + windows/amd64 -> dist/
./scripts/build.sh armv7
.\scripts\build.ps1 all          # Windows 下等价

go build -tags with_gvisor ./...
go vet ./...
go test ./internal/... -count=1
gofmt -l cmd internal            # 必须无输出
node --check internal/webui/dist/app.js   # 改了前端就跑
```

本地跑一个实例（不要用真实配置，会改动数据库）：

```sh
mkdir -p /tmp/seno-dev/config
./dist/seno-linux-amd64 serve -config /tmp/seno-dev/config/config.yaml
```

没有 `config.yaml` 会进引导页；想跳过引导，就直接写一份最小配置（`listen.mixed` + `listen.api` 两行即可）。

## 2. 目录与职责

| 位置 | 职责 | 别放什么 |
|---|---|---|
| `cmd/seno` | 子命令解析、退出码 | 业务逻辑 |
| `internal/app` | 装配：配置、日志、库、入站、调度、API、TUN、看门狗 | 协议细节 |
| `internal/config` | 配置结构与校验，路径从配置文件位置推导 | 运行时状态 |
| `internal/rule` | 规则引擎、目标、规则集、geo 数据 | 拨号 |
| `internal/probe` | 探测：检查链、结果表、调度注册 | 选路 |
| `internal/runtime` | 选路执行、连接表、流量采样 | 协议实现 |
| `internal/outbound` | 各协议出站（移植来的代码集中在 `hy1` / `snell` / `ssr`） | 业务判断 |
| `internal/inbound` | mixed 端口 | |
| `internal/api` | HTTP API、鉴权、同源校验 | 页面逻辑 |
| `internal/webui/dist` | 内嵌前端：`index.html` / `app.js` / `style.css` | 构建产物（无构建步骤） |
| `internal/assets/templates` | 出厂模板：`config.example` 之外的 `rules/`、`sources/` | 用户改过的文件 |
| `scripts/` | 构建、安装（`install.sh` 一个脚本管装/升/卸） | 一次性调试脚本（那些放 `tmp/`） |

`config/` 与 `dist/` 都是运行期/构建期目录，不进仓库。`tmp/` 整个被忽略，随便放临时脚本。

## 3. 代码约定

- **注释写"为什么"**，不写"做了什么"。上面那些挑剔的注释（`// 为什么先停服务再换二进制`）是刻意留的，改动时保留。
- **对用户的文案一律中文、说人话**：不要在 UI 或错误信息里出现绝对路径、`.bak`、`OK/FAIL`、`go1.27.5` 这类实现细节。要报错就报"哪个字段、什么原因、怎么改"。
- **错误处理**：不吞错。后台 goroutine 里的错误至少进日志，涉及启动路径的必须让 `boot.fail` 拿到。
- **配置字段全部可选**：新增字段给默认值，并在 `config.example.yaml` 与 `docs/configuration.md` 里同步。
- **不做自动兜底**：端口绑不上就失败并说明原因，不悄悄换端口；配置写错就拒绝启动，不带着坏配置跑。
- **单进程、单队列**：所有检测走 `internal/sched` 这一条队列，不要在别处起定时器。
- **新协议**：`internal/outbound/<proto>.go` + `internal/model` 里的协议常量 + collector 解析 + 一条单测。移植第三方代码记进 `THIRD_PARTY.md`。

## 4. 前端约定

- 零依赖、无构建：`internal/webui/dist/app.js` 一个文件，改完 `node --check` 直接生效（内嵌进二进制，要重新构建才看得到）。
- 页面是 `views` 对象里的函数，路由 `#/overview`、`#/nodes`、`#/targets`、`#/rules`、`#/connections`、`#/usage`、`#/logs`、`#/settings`、`#/doctor`。
- 表格用 `.table-wrap > table` + `colgroup` 定宽（`table-layout: fixed` 是默认），长字段（ID、地址）要 `text-overflow: ellipsis`；不要在窄格里让 URL 断词换行。
- 可留空的输入框标签写「默认 xx」，`xx` 取真实默认值，不要写"留空用设置页的值"。
- 图标一律内联 SVG，不用 emoji；状态不要用孤立的小圆点，写清楚「通过 / 已停用 / 有错」。
- 弹窗（`dialog`）负责所有编辑，页面本身只读。

## 5. 测试与验收

- 改了探测/选路：跑 `go test ./internal/probe/... ./internal/runtime/...`，并在本地实例上看概览页的调度器与目标卡。
- 改了规则语义：`go test ./internal/rule/...`，重点看 `config_builtin_test.go`（只在规则为空时铺预置、删掉不复活、预置可改）。
- 改了 UI：起本地实例逐页截图对比，确认没有 console error、没有横向溢出。
- 提交前统一跑第 1 节那五条命令。

## 6. 提交

- 一件事一个提交，信息用中文，说清**为什么**而不只是改了什么。
- 换行一律 LF（`.gitattributes` 强制），只有 `*.ps1` / `*.bat` / `*.cmd` 保留 CRLF。
- 破坏性变更可以直接做（项目未承诺兼容），但要在提交信息里写影响面。
- 不提交：二进制、`dist/`、`config/config.yaml`、`config/data`、`config/logs`、任何含 token 或订阅地址的文件。

## 7. 常见踩坑

| 症状 | 原因 |
|---|---|
| 发布出去 TUN 起不来 | 构建时漏了 `-tags with_gvisor`，用脚本构建 |
| 换了二进制报 `Text file busy` | 没先停服务，`scripts/install.sh` 里已经先 stop 再 `mv` |
| 面板打开是白屏 / 样式没变 | 前端是 `go:embed` 进去的，改完要重新构建 |
| 规则改了不生效 | 文件顺序 = 优先级，且 `private` 段与 `final` 是固定边界 |
| 改测速上限后探测结论全空 | 早期实现会重建 Runner，现已改为 `SetLimits`，别改回去 |
| 直连把流量又送回自己 | `tun.direct_interface` / `direct_mark` 没配，直连没绕开 TUN |
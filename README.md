# Seno

**检测驱动选路的单进程代理**：一个 Go 二进制，提供局域网可用的 HTTP / SOCKS5 代理与 TUN 接入，按目标域名从节点池里自动挑出**实测可用且最快**的那条路径，自带内嵌 Web 面板。

跟 mihomo 这类工具的本质区别：**没有人工策略组**。一条路径属于哪个集合，完全由"它能不能通过某个检测条件"决定；你写的是检测目标和检查链，不是节点名字。

当前版本 **v0.3.0**，面向 1 GB 内存级的小主机（armv7 / arm64 / amd64），Windows 上可用代理端口与 TUN。许可证 GPL-3.0。

## 能做什么

| 能力 | 说明 |
|---|---|
| 节点采集 | 订阅源（Clash / base64 / URI 列表 / 归档包）、手动粘贴，去重后进 SQLite |
| 协议 | shadowsocks / SSR / vmess / vless / trojan / hysteria / hysteria2 / snell / mieru / socks5 / http |
| 探测 | 两层：204 存活层 + 业务目标层（GitHub / Gemini / X / YouTube / Telegram，可加） |
| 选路 | 只按速度（有吞吐用吞吐，没吞吐用 TTFB），按注册域名 60 秒粘性、同域名不分散 |
| 调度 | 所有检测排同一条队列串行执行，优先级 + fixed delay + 忙时退让 + 够用即跳过 |
| 接入 | mixed 端口（HTTP + SOCKS5 同端口）+ TUN（Linux / Windows）+ fake-ip DNS |
| 面板 | 内嵌单页 Web UI，零依赖无构建：概览 / 节点 / 目标 / 规则 / 连接 / 流量 / 日志 / 设置 / 诊断 |
| 运维 | 单文件分发、`config/` 一目录装完所有状态、内存看门狗、日志轮转 |

## 安装

安装、升级、回滚、卸载都是同一个脚本 `install.sh`，单文件、无依赖，release 里也带一份，新机器不用 clone 仓库。

**一条命令装**

```sh
curl -fsSL https://github.com/FanchangWang/seno/releases/latest/download/install.sh | sudo sh
```

国内直连 GitHub 不稳定时，改用加速镜像拿脚本（脚本下载二进制时也会自己依次换源）：

```sh
curl -fsSL https://gh-proxy.org/https://github.com/FanchangWang/seno/releases/latest/download/install.sh | sudo sh
```

**已经有脚本的机器**：

```sh
sudo sh install.sh                 # 取最新 release，按 uname -m 自动选 amd64 / arm64 / armv7
sudo sh install.sh -v v0.3.0       # 指定版本
```

脚本会：从 GitHub Release 下载对应平台二进制（直连 GitHub，不通依次换 `gh-proxy.org`、`ghproxy.net`）→ 装到 `/opt/seno` → 写 systemd unit 并启动 → 预下载 `geosite.dat` / `geoip.dat` 到 `config/data`，省掉引导页里等十几 MB。

**从源码构建（需要 Go 1.22+）**

```sh
./scripts/build.sh all                 # 或 armv7 / arm64 / amd64 / win
sudo sh scripts/install.sh -b dist/seno-linux-armv7
```

有 `dist/` 时脚本会优先用它，不必联网。

**升级与回滚**：同一条命令，只换二进制并重启，`config/` 与数据库不动。

```sh
sudo sh install.sh                 # 升到最新
sudo sh install.sh -v v0.3.0       # 切到指定版本（回滚也是它）
```

**卸载**：停服务、删 unit，默认保留 `config/`；连数据一起删加 `--purge`。

```sh
sudo sh install.sh --uninstall
sudo sh install.sh --uninstall --purge
```

没有 systemd 的环境（容器、精简系统）脚本会改用 `setsid nohup` 起进程；Windows 下直接下 release 里的 `seno-windows-amd64.exe` 运行。

发布由 `.github/workflows/release.yml` 负责：推 `vX.Y.Z` 标签即自动跑单测、构建 linux-amd64 / linux-arm64 / linux-armv7 / windows-amd64 四个产物，连同 `sha256sums.txt`、`install.sh` 一起发布；同名 tag 重推时覆盖已有 release 的资产。

## 第一次启动

没有 `config/config.yaml` 时进程不会直接报错，而是只在回环上起一个引导页：

```text
http://127.0.0.1:9090      # 本机；远程访问用 ssh 端口转发，或先改监听地址
```

引导页五步：代理入口 → DNS 与 TUN → 节点来源 → 服务分流（可勾选要预置的出厂探测目标和配套规则，默认全选）→ 下载与日志。填完自动写盘并继续启动，不用重启进程。期间后台已经在预下载 geo 数据（`geosite.dat` / `geoip.dat`），进度实时显示。

概览页会等第一轮探测出结论再放行——探测没跑完时节点可用性是空的，进去了也什么都干不了。

## 接入方式

**代理端口**（默认 `0.0.0.0:7890`，HTTP 与 SOCKS5 共用）：

```sh
curl -x http://<设备IP>:7890 https://example.com
```

浏览器与系统代理填同一个地址即可。开放到局域网时建议在「系统设置」里生成一个 API Token，否则同网段任何人都能改配置。

**TUN**（Linux / Windows）：打开 `tun.enabled` 并重启核心，整机流量按域名分流；DNS 走 fake-ip，回环与私有网段自动排除。TUN 需要 `CAP_NET_ADMIN`，`install.sh` 写的 systemd unit 已经给了这一项。

**面板** `http://<设备IP>:9090`：

| 页面 | 作用 |
|---|---|
| 运行概览 | 节点可用性、探测目标、调度器时间轴 |
| 节点列表 | 池里的节点、批量启停 / 立即探测；「来源」页管订阅与手动节点（可按来源独立开关「直连」，绕过内置代理） |
| 探测目标 | 每个目标的检查链、探测周期、通过的路径 |
| 分流规则 | 先生效 / 后生效两段，可增删改、上下移动 |
| 连接明细 | 实时连接、命中的规则与节点、域名绑定 |
| 流量统计 | 今天 / 近 7 天 / 近 30 天，按节点 / 目标 / 域名 |
| 运行日志 | 访问日志与事件 |
| 系统设置 | 监听、DNS、TUN、探测参数、配置导入导出 |
| 诊断 | 5 份配置文件体检 + 运行环境自检 |

## 常用命令

```sh
seno                        # 等同 seno serve，读二进制同目录的 config/config.yaml
seno serve -config ./config # 指定配置目录
seno serve -api 0.0.0.0:9090 # 覆盖面板监听（代理端口 / DNS / token 以配置为准）
seno collect                # 拉取所有来源并合并进节点池
seno import <文件|URL>       # 一次性导入一份 Clash 配置或 URI 列表
seno geo -force             # 刷新 geosite.dat / geoip.dat
seno prune -days 7          # 清理超过保留期的 orphan 节点
seno config check           # 离线体检 5 份配置文件，坏了非 0 退出
seno doctor                 # 自检运行环境（目录 / 磁盘 / 内存 / TUN / 端口）
seno version                # 版本号
```

查询类操作（`status` / `nodes` / `events` / `explain`）不提供 CLI，都在 Web UI 与 HTTP API 里。

## 目录

```text
/opt/seno/
  seno                二进制
  config/             配置 + 运行期数据都在这一个目录
    config.yaml
    rules/            rules.yaml / targets.yaml / rulesets.yaml
    sources/          sources.yaml、manual.txt
    data/             seno.db、geosite.dat、geoip.dat
    logs/             轮转日志 + systemd 标准输出
    tmp/              来源解压临时目录
```

整个 `config/` 拷走就是完整迁移，`rm -rf config/data` 就是清库。缺了 `rules/` 或 `sources/` 会按内置模板补回。

## 配置与文档

- [配置字段参考](docs/configuration.md)——主配置每一段的默认值与含义
- [分流规则 / 探测目标 / 节点来源](docs/rules.md)——三份运行时文件怎么写
- [架构说明](docs/architecture.md)——包职责、启动顺序、一次连接的路径
- [变更记录](docs/CHANGELOG.md)——对外可见的能力变化
- [开发约定](AGENTS.md)——构建、测试、目录约定、提交规范
- [第三方代码](THIRD_PARTY.md)——移植来源与提交号

## 许可证

GPL-3.0。实现阶段移植了 mihomo 的部分传输层代码（ssr / snell / kcptun / simple-obfs / v2ray-plugin 等），按其许可证要求整体以 GPL-3.0 分发，来源与提交号记录在 [THIRD_PARTY.md](THIRD_PARTY.md)。

# 配置参考

Seno 的所有配置都在**安装目录的 `config/`** 下，不在二进制旁边散落 `data/`、`logs/`。路径一律由配置文件的位置推导，跟启动时的工作目录无关。

```text
<安装根>/config/
  config.yaml        主配置（不入库，含 token）
  rules/             rules.yaml / targets.yaml / rulesets.yaml
  sources/           sources.yaml + manual.txt
  data/              seno.db、geosite.dat、geoip.dat
  logs/              seno.log、seno.out
  tmp/               来源解压临时目录
```

首次启动时如果没有 `config.yaml`，会先起一个只监听回环的引导页，填完表单后自动写盘并继续启动，不用重启进程。缺 `rules/`、`sources/` 时会用内置模板补齐（只补缺的文件，不覆盖你改过的）。

主配置的样例见 [`config/config.example.yaml`](../config/config.example.yaml)，下面按段说明。所有字段都允许省略，省略即取默认值；写了不认识的字段会直接报错，不静默忽略。

## listen

| 字段 | 默认 | 说明 |
|---|---|---|
| `mixed` | `0.0.0.0:7890` | HTTP 与 SOCKS5 共用同一个端口 |
| `api` | `127.0.0.1:9090` | Web UI / HTTP API 监听地址 |
| `api_token` | 空 | 非本机访问改配置时要带的 Bearer Token；留空表示只有本机可以改 |

端口不做自动兜底：配置写哪个就用哪个，绑不上直接启动失败并报出原因（端口该换哪个由人决定）。

## dns

| 字段 | 默认 | 说明 |
|---|---|---|
| `enable_ipv6` | `false` | 关闭时只接管 IPv4，IPv6 目标直连 |
| `servers` | `223.5.5.5`、`119.29.29.29` | 上游 DNS，按顺序尝试，每台单独计时 |
| `timeout` | `3s` | 单台上游的超时 |
| `fake_ip_range` | `198.18.0.0/16` | fake-ip 网段，不能与 TUN 地址重叠 |
| `listen` | 空 | 空 = 不监听；TUN 开启时留空会自动监听「本机出口 IP:53」，也可写 `0.0.0.0:53` |

## tun

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | `false` | 是否接管整机流量 |
| `name` | `seno0` | 设备名（Windows 上是 wintun 适配器名） |
| `address` | `198.19.0.1/30` | TUN 自身地址，不能落在 `fake_ip_range` 内 |
| `address6` | `fd00::1/126` | `enable_ipv6: true` 时使用 |
| `mtu` | `1500` | |
| `auto_route` | `true` | 自动写默认路由与 `ip rule` |
| `stack` | `gvisor` | `gvisor` 或 `mips`；gvisor 需要编译时带 `with_gvisor` tag，构建脚本已经带上了 |
| `direct_interface` | `auto` | 直连流量绑哪张网卡，`auto` = 按默认路由判断；用来防止自己吞自己 |
| `direct_mark` | `0x2333` | 直连拨号的 `SO_MARK`，配合 `auto_route` 的 `ip rule` 绕开 TUN |

## probe

| 字段 | 默认 | 说明 |
|---|---|---|
| `default_interval` | `10m` | 默认探测周期（每个目标可以单独覆盖，`default` 目标恒定用它） |
| `concurrency` | `4` | 单轮探测的并发拨号数 |
| `max_paths_per_target` | `64` | 每个目标单轮最多测几条路径；目标里的 `budget` 优先 |
| `max_bytes` | `5MB` | 下载测速单次读取上限，支持 `b/k/m/g` 后缀；目标的 `download_bytes` 优先 |
| `timeout` | `30s` | 单条路径的超时；目标里的 `timeout` 优先 |
| `stale_after` | `30m` | 结论多久没用就标记为陈旧（陈旧结论仍参与兜底，排在新鲜结论之后） |

## runtime

| 字段 | 默认 | 说明 |
|---|---|---|
| `dial_retry` | `2` | 出站握手失败的重试次数 |
| `breaker_failures` | `3` | 连续失败几次后熔断该节点 |
| `breaker_cooldown` | `10m` | 熔断冷却时间 |

## log

| 字段 | 默认 | 说明 |
|---|---|---|
| `level` | `info` | `debug` / `info` / `warn` / `error` |
| `max_size_mb` | `10` | 单个日志文件上限 |
| `max_files` | `3` | 轮转保留个数 |
| `dir` | `logs` | 相对 `config/` |
| `access` | `true` | 每条连接一行访问日志；关闭后只记节点变化 |
| `console` | `true` | 同时输出到标准错误，前台运行能直接看到 |

## storage

| 字段 | 默认 | 说明 |
|---|---|---|
| `path` | `data/seno.db` | SQLite 位置，相对 `config/`；纯 Go 驱动，无 cgo |
| `retention_days` | `7` | 探测历史与事件的保留天数（流量表固定保留 400 天） |

## fetch

| 字段 | 默认 | 说明 |
|---|---|---|
| `github_mirror` | 空 | GitHub 加速前缀，命中 `github.com` / `*.githubusercontent.com` 时改写成 `<前缀>/<原始URL>`。空 = 直连。环境变量 `SENO_GITHUB_MIRROR` 优先 |

## 改配置的三种方式

1. **Web UI**：大部分字段在「系统设置」里改，保存即生效（端口与 TUN 这类需要重启的会提示）。
2. **引导页**：没有 `config.yaml` 时首次启动自动进入。
3. **手改 YAML**：可以，但规则 / 目标 / 来源建议走 UI——手改时顺序、校验都要自己保证，写坏了启动会拒绝。

改完可以用 `seno config check` 离线体检 5 份文件，`seno doctor` 再看环境（目录可写、磁盘、内存、TUN 设备、端口）。
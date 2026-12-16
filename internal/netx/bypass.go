package netx

import "github.com/FanchangWang/seno/internal/config"

// NewBypass 按当前平台返回直连绕行实现：
// linux 用 SO_MARK + 独立路由表，其他平台（Windows/ macOS）为空操作。
func NewBypass(cfg config.TUN) Bypass { return newBypass(cfg) }

// IPv6Usable 报告这台机器是否有可用的 IPv6 出口（结果只算一次）。
//
// 免费源里有大量 hysteria2 节点只给 IPv6 地址；在没有 global IPv6 地址的机器上
// （比如只从 RA 拿到 fe80:: 的小主机），这些连接只会在重传里耗尽超时，
// 既拿不到结论又占内存。拨号前用它快速否决，比事后等超时划算。
func IPv6Usable() bool { return ipv6Usable() }

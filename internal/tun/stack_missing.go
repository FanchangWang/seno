//go:build !with_gvisor

package tun

// stackBuilt 表示本次构建里带上了 gvisor 协议栈。
// sing-tun 的协议栈要用 -tags with_gvisor 才编进来，没带的时候 TUN 一启动就会报错，
// 所以这里提前判掉，让面板如实说"这次构建没有 TUN"，而不是启动后突然失败。
const stackBuilt = false

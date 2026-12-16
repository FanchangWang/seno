//go:build with_gvisor

package tun

// stackBuilt 表示本次构建里带上了 gvisor 协议栈（-tags with_gvisor）。
const stackBuilt = true

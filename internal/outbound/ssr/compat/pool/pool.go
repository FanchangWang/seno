// Package pool 是 mihomo common/pool 的最小替代：只按需分配，不做复用。
// 移植来的 SSR 代码需要 Get/Put 与 buffer 版本，语义保持不变即可。
package pool

import "bytes"

// RelayBufferSize 与 mihomo 的常量保持一致（SSR obfs 中转缓冲区）。
const RelayBufferSize = 2048

func Get(n int) []byte { return make([]byte, n) }

func Put([]byte) {}

func GetBuffer() *bytes.Buffer { return &bytes.Buffer{} }

func PutBuffer(*bytes.Buffer) {}

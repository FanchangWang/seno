// Package randv2 是随机数的最小封装，语义与 metacubex/randv2 用到的部分一致。
// SSR 的填充长度、obfs 噪声都只用到这里三个函数。
package randv2

import (
	"math/rand/v2"
)

func IntN(n int) int { return rand.IntN(n) }

func Float64() float64 { return rand.Float64() }

func Uint32() uint32 { return rand.Uint32() }

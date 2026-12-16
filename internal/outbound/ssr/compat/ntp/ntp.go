// Package ntp 替代 mihomo 的网络校时：直接用系统时间。
package ntp

import "time"

func Now() time.Time { return time.Now() }

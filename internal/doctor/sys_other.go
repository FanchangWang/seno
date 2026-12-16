//go:build !linux && !windows

package doctor

import "fmt"

// 其它平台（darwin 等）只做通用检查，这三项报"不支持"而不是猜一个数字。

func diskFree(dir string) (free, total int64, err error) {
	return 0, 0, fmt.Errorf("本平台不支持")
}

func memAvailable() (avail, total int64, err error) {
	return 0, 0, fmt.Errorf("本平台不支持")
}

func tunDevice() (string, error) {
	return "", fmt.Errorf("本平台没有 TUN 实现")
}

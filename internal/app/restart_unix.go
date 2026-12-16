//go:build !windows

package app

import (
	"os"
	"syscall"
)

// restartExec 用同一个可执行文件原地替换当前进程。
// Go 的监听 fd 都是 CLOEXEC，exec 时会自动关闭，端口随之释放，
// 所以新进程可以直接绑定同一地址，不需要外部守护脚本。
func restartExec(exe string, args []string) error {
	argv := append([]string{exe}, args...)
	return syscall.Exec(exe, argv, os.Environ())
}

//go:build windows

package app

import (
	"os"
	"os/exec"
)

// restartExec 在 Windows 上起一个子进程再退出当前进程。
//
// Windows 没有 exec 语义，父进程退出前端口不会释放；子进程靠环境变量
// SENO_START_DELAY 先等一会儿再监听，避免 bind 冲突。
func restartExec(exe string, args []string) error {
	cmd := exec.Command(exe, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = nil
	cmd.Env = append(os.Environ(), "SENO_START_DELAY=1500ms")
	if err := cmd.Start(); err != nil {
		return err
	}
	// 父进程立刻退出：子进程独立运行，日志继续写到同一个标准输出。
	os.Exit(0)
	return nil
}

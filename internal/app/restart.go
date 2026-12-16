package app

import (
	"os"
)

// Restart 用同一个可执行文件与同样的参数重启当前进程。
//
// 用途是 Web UI 的"重启核心"：配置、规则、目标的改动里有一部分（监听地址、
// TUN、DNS）只能靠重新初始化生效，重启比做热重载可靠得多。
//
// 命令行只有配置目录与 Web UI 监听两项，重启时原样带过去即可；
// 新进程要等旧进程释放端口，这件事通过环境变量交给 restartExec 处理。
func Restart() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return restartExec(exe, append([]string{}, os.Args[1:]...))
}

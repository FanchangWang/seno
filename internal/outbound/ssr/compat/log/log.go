// Package log 只提供移植代码用到的 Warnln，输出到标准错误。
package log

import (
	"fmt"
	"os"
)

func Warnln(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

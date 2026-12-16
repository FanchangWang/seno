// Package logx 提供带大小轮转的 slog 日志器。
// 轮转规则与需求 3.8 一致：单文件 max_size_mb，最多 max_files 个历史文件。
package logx

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// rotateWriter 是只做"满则轮转"的最小实现：seno.log → seno.log.1 → seno.log.2。
// 不用第三方库是因为这里只需要按大小切分，且必须能在 armv7 上零依赖跑。
type rotateWriter struct {
	mu      sync.Mutex
	path    string
	maxSize int64
	maxKeep int
	f       *os.File
	size    int64
}

func newRotateWriter(path string, maxSizeMB, maxKeep int) (*rotateWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	w := &rotateWriter{path: path, maxSize: int64(maxSizeMB) << 20, maxKeep: maxKeep}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *rotateWriter) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w.f = f
	w.size = st.Size()
	return nil
}

func (w *rotateWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.size+int64(len(p)) > w.maxSize {
		if err := w.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

// rotate 关闭当前文件，把历史文件依次后移，然后重开空文件。
func (w *rotateWriter) rotate() error {
	if err := w.f.Close(); err != nil {
		return err
	}
	// seno.log.(n-1) 删掉，其余依次 +1
	oldest := fmt.Sprintf("%s.%d", w.path, w.maxKeep)
	_ = os.Remove(oldest)
	for i := w.maxKeep - 1; i >= 1; i-- {
		from := fmt.Sprintf("%s.%d", w.path, i)
		to := fmt.Sprintf("%s.%d", w.path, i+1)
		if _, err := os.Stat(from); err == nil {
			_ = os.Rename(from, to)
		}
	}
	if err := os.Rename(w.path, w.path+".1"); err != nil && !os.IsNotExist(err) {
		return err
	}
	return w.open()
}

func (w *rotateWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// Options 描述日志输出位置与轮转参数。
type Options struct {
	Level     string
	Dir       string // 为空则只写标准错误
	MaxSizeMB int
	MaxFiles  int
	// Console 为 true 时在写文件的同时也写标准错误，前台运行能直接看到日志。
	Console bool
}

// level 是全局日志级别，用 LevelVar 是为了让设置页改级别立即生效（不用重启）。
var level slog.LevelVar

// ParseLevel 把配置里的级别名映射成 slog 级别，未知值按 info。
func ParseLevel(name string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// SetLevel 热更新全局日志级别。
func SetLevel(name string) { level.Set(ParseLevel(name)) }

// New 返回 logger 与需要关闭的 writer（Dir 为空时 closer 为 nil）。
func New(o Options) (*slog.Logger, io.Closer, error) {
	level.Set(ParseLevel(o.Level))
	opts := &slog.HandlerOptions{Level: &level, AddSource: false}

	var out io.Writer = os.Stderr
	var closer io.Closer
	if o.Dir != "" {
		w, err := newRotateWriter(filepath.Join(o.Dir, "seno.log"), o.MaxSizeMB, o.MaxFiles)
		if err != nil {
			return nil, nil, err
		}
		out = w
		closer = w
		if o.Console {
			out = io.MultiWriter(w, os.Stderr)
		}
	}
	return slog.New(slog.NewTextHandler(out, opts)), closer, nil
}

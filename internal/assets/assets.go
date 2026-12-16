// Package assets 持有随二进制分发的出厂模板，用于空目录初始化。
// 模板覆盖 rules/ 与 sources/，其余目录首次启动时自动创建。
package assets

import (
	"embed"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

//go:embed templates
var FS embed.FS

// Install 把内置模板释放到 dir 下，已存在的文件跳过不覆盖。
// 返回实际写入的相对路径列表。
func Install(dir string) ([]string, error) {
	var wrote []string
	err := fs.WalkDir(FS, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel("templates", p)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, rel)
		if _, err := os.Stat(dst); err == nil {
			return nil
		}
		data, err := FS.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return err
		}
		wrote = append(wrote, rel)
		return nil
	})
	sort.Strings(wrote)
	return wrote, err
}

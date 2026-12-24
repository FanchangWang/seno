// Package source 负责按 sources/sources.yaml 拉取并解析节点来源（需求 3.6 / 4.1）。
package source

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/FanchangWang/seno/internal/collector"
	"github.com/FanchangWang/seno/internal/config"
	"github.com/FanchangWang/seno/internal/fetchx"
	"github.com/FanchangWang/seno/internal/version"
	"gopkg.in/yaml.v3"
)

type File struct {
	Version int      `yaml:"version"`
	Sources []Source `yaml:"sources"`
}

type Source struct {
	ID        string          `yaml:"id"`
	Type      string          `yaml:"type"` // archive / raw / local
	URL       string          `yaml:"url"`
	Path      string          `yaml:"path"` // type=local 的本地目录；type=archive 的包内子目录
	Interval  config.Duration `yaml:"interval"`
	Enabled   bool            `yaml:"enabled"`
	Dialects  []string        `yaml:"dialects,omitempty"`
	OnMissing string          `yaml:"on_missing"` // keep / prune
	// Direct 让这条来源绕过内置代理、只从本机网络出去。
	// 不写或 false 时走内置规则分流——注意这不等于"走代理"：规则里判直连的
	// 地址（例如 gitlab.com 段落没被代理规则覆盖时）照样直连。
	Direct bool `yaml:"direct"`
}

func Load(path string) (*File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f File
	if err := yaml.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

// Validate 只做结构与引用检查，不碰网络。写盘前也用它兜一遍。
func (f *File) Validate() error {
	if f.Version != 1 {
		return fmt.Errorf("sources.version 只支持 1")
	}
	ids := map[string]bool{}
	for i := range f.Sources {
		s := &f.Sources[i]
		if s.ID == "" {
			return fmt.Errorf("第 %d 个来源缺少 id", i+1)
		}
		if ids[s.ID] {
			return fmt.Errorf("来源 id 重复: %s", s.ID)
		}
		ids[s.ID] = true
		switch s.Type {
		case "archive", "raw":
			if s.URL == "" {
				return fmt.Errorf("来源 %s 的 type=%s 需要 url", s.ID, s.Type)
			}
			// path 对 archive 是"包内子目录"，对 raw 没有意义。
			s.Path = strings.Trim(strings.ReplaceAll(s.Path, "\\", "/"), "/")
			if s.Type == "raw" {
				s.Path = ""
			} else if strings.Contains(s.Path, "..") {
				return fmt.Errorf("来源 %s 的包内子目录不能包含 ..", s.ID)
			}
		case "local":
			if s.Path == "" {
				return fmt.Errorf("来源 %s 的 type=local 需要 path", s.ID)
			}
		default:
			return fmt.Errorf("来源 %s 的 type 只能是 archive/raw/local", s.ID)
		}
		if s.OnMissing == "" {
			s.OnMissing = "keep"
		}
		if s.OnMissing != "keep" && s.OnMissing != "prune" {
			return fmt.Errorf("来源 %s 的 on_missing 只能是 keep/prune", s.ID)
		}
	}
	return nil
}

// Save 原子写回 sources.yaml：先落 .tmp，按同一套 Load 校验通过才 rename，
// 并把上一版留成 .bak（与其它配置的保存约定一致，出问题可以直接拷回来）。
func Save(path string, f *File) error {
	if err := f.Validate(); err != nil {
		return err
	}
	raw, err := yaml.Marshal(f)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if _, err := Load(tmp); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("写入校验失败: %w", err)
	}
	if old, err := os.ReadFile(path); err == nil {
		_ = os.WriteFile(path+".bak", old, 0o644)
	}
	return os.Rename(tmp, path)
}

// Fetch 拉取并解析一个来源。返回的结果尚未去重。
func Fetch(ctx context.Context, s Source, workDir string, client *http.Client) (*collector.Result, error) {
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	switch s.Type {
	case "local":
		abs, err := filepath.Abs(s.Path)
		if err != nil {
			return nil, err
		}
		st, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("本地路径不可用: %w", err)
		}
		// 目录是"一堆节点文件"，文件是"一行一个 URI"（Web UI 的手动节点就走这条）。
		if st.IsDir() {
			return collector.WalkDir(abs, s.Dialects, s.ID), nil
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, err
		}
		return parseBlob(data, s), nil
	case "raw":
		data, err := httpGet(ctx, client, s.URL)
		if err != nil {
			return nil, err
		}
		return parseBlob(data, s), nil
	case "archive":
		data, err := httpGet(ctx, client, s.URL)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			return nil, err
		}
		dir, err := os.MkdirTemp(workDir, "src-"+s.ID+"-*")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		if err := unzip(data, dir); err != nil {
			return nil, fmt.Errorf("解包失败: %w", err)
		}
		// zip 通常多一层顶层目录，往下钻一级。
		root := dir
		if entries, err := os.ReadDir(dir); err == nil && len(entries) == 1 && entries[0].IsDir() {
			root = filepath.Join(dir, entries[0].Name())
		}
		// 仓库根目录往往混着大量历史归档（例如 ipupdate 的 clash/ 与 xray/ 是旧节点），
		// 真正在维护的活跃集在某个子目录里（ipp/）。指定 path 时只采该子树。
		if p := strings.Trim(strings.ReplaceAll(s.Path, "\\", "/"), "/"); p != "" {
			sub := filepath.Join(root, filepath.FromSlash(p))
			if st, err := os.Stat(sub); err != nil || !st.IsDir() {
				return nil, fmt.Errorf("来源 %s 的子目录不存在: %s", s.ID, p)
			}
			root = sub
		}
		return collector.WalkDir(root, s.Dialects, s.ID), nil
	}
	return nil, fmt.Errorf("未知来源类型 %q", s.Type)
}

// parseBlob 解析一份内容：既可能是纯 URI 列表，也可能是 Clash/mihomo 的 YAML 配置
// （proxies 列表）。先按 Clash 配置解析，拿不到节点再退回 URI 文本，
// 否则订阅 mihomo 配置会一律"解析出 0 个节点"。
func parseBlob(data []byte, s Source) *collector.Result {
	if nodes, skipped, dropped, cerr := collector.ParseClash(data, s.ID); cerr == nil && len(nodes) > 0 {
		return &collector.Result{Nodes: nodes, Skipped: skipped, DroppedKeys: dropped, Files: 1}
	}
	return collector.ParseRawText(data, s.ID)
}

func httpGet(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	// GitHub 源统一走配置里的加速前缀，非 GitHub 地址原样返回。
	url = fetchx.Rewrite(url)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", version.UA())
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	// 节点包一般几 MB，上限 64 MiB 防止误拉大文件把内存打爆。
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

// unzip 解包到 dst，拒绝跳出目标目录的条目（zip slip）。
func unzip(data []byte, dst string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	cleanDst := filepath.Clean(dst) + string(os.PathSeparator)
	for _, f := range zr.File {
		target := filepath.Join(dst, f.Name)
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), cleanDst) {
			return fmt.Errorf("压缩包含非法路径 %q", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			rc.Close()
			return err
		}
		// 单个成员 32 MiB 上限
		_, cerr := io.Copy(out, io.LimitReader(rc, 32<<20))
		out.Close()
		rc.Close()
		if cerr != nil {
			return cerr
		}
	}
	return nil
}

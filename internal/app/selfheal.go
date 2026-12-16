package app

import (
	"os"
	"path/filepath"

	"github.com/FanchangWang/seno/internal/checks"
)

// checkAndHeal 在启动前体检配置，不通过时尝试用上一版 .bak 恢复一次。
//
// 为什么只在启动时做：运行期的保存（/api/settings、/api/targets 等）本来
// 就是"写前校验、写时留 bak"，坏配置进不了运行态；会坏到起不来的情况只有
// 手改文件或被外部脚本覆盖。这种情况下进程连 Web UI 都打不开，只能自愈。
//
// 返回值 healed 非空表示确实换了文件，调用方要明确告诉用户；如果回滚后错误
// 没变少，会把文件原样放回去——宁可报错也不能把用户刚写的东西换成更旧的备份。
func checkAndHeal(configPath string) (rep checks.Report, healed []string) {
	rep = checks.Run(configPath)
	if rep.OK {
		return rep, nil
	}

	// 只回滚体检没通过的那几份。无差别覆盖所有有 .bak 的文件会把本来好的
	// config.yaml / targets.yaml 换成旧版，回滚一次反而可能引入新的不一致
	// （比如旧 targets 里没有新规则引用的目标），所以按 Items 精确点名。
	bad := make(map[string]bool, len(rep.Items))
	for _, it := range rep.Items {
		if !it.OK {
			bad[it.File] = true
		}
	}

	type original struct {
		path string
		raw  []byte
		ok   bool
	}
	originals := make([]original, 0, len(bad))
	for _, rel := range checks.ConfigFiles() {
		if !bad[rel] {
			continue
		}
		p := filepath.Join(rep.Root, rel)
		raw, rerr := os.ReadFile(p)
		originals = append(originals, original{path: p, raw: raw, ok: rerr == nil})
		if rerr != nil {
			continue
		}
		bak, berr := os.ReadFile(p + ".bak")
		if berr != nil {
			continue
		}
		if werr := os.WriteFile(p, bak, 0o644); werr == nil {
			healed = append(healed, rel)
		}
	}
	if len(healed) == 0 {
		return rep, nil
	}

	if rep2 := checks.Run(configPath); rep2.Errors < rep.Errors {
		return rep2, healed
	}

	for _, o := range originals {
		if !o.ok {
			_ = os.Remove(o.path)
			continue
		}
		_ = os.WriteFile(o.path, o.raw, 0o644)
	}
	return rep, nil
}

// Package doctor 做运行环境自检：配置能不能加载、目录能不能写、盘和内存够不够、
// TUN 设备在不在、端口有没有被占。它是给"起不来"和"起来了但不对劲"两种情况用的，
// 所以只做只读探测 + 一次临时文件写入，不改任何状态。
//
// 与 internal/checks 的分工：checks 只看配置文件的正确性（离线、纯解析），
// doctor 看这台机器能不能跑起来，并且把配置检查作为其中一项复用。
package doctor

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/FanchangWang/seno/internal/checks"
	"github.com/FanchangWang/seno/internal/config"
)

// 三种状态。skip 用来说明"这条在本平台不适用"，不算问题。
const (
	StatusOK   = "ok"
	StatusWarn = "warn"
	StatusFail = "fail"
	StatusSkip = "skip"
)

// Check 是一条自检结果。
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	// Hint 是"该怎么办"。只对 warn/fail 有值：知道哪坏了却不知道下一步，等于没说。
	Hint string `json:"hint,omitempty"`
}

// Report 是一次自检的完整结果。
type Report struct {
	Root   string            `json:"root"`
	OK     bool              `json:"ok"`
	Fails  int               `json:"fails"`
	Warns  int               `json:"warns"`
	Checks []Check           `json:"checks"`
	Env    map[string]string `json:"env"`
}

// Options 控制哪些检查要跳过。
type Options struct {
	// SkipPorts 由 HTTP 接口传 true：服务正在跑，端口当然被自己占着，
	// 这时候报"端口被占用"只会制造假问题。
	SkipPorts bool
}

func (r *Report) add(c Check) {
	switch c.Status {
	case StatusFail:
		r.Fails++
	case StatusWarn:
		r.Warns++
	}
	r.Checks = append(r.Checks, c)
}

// Run 跑一遍自检。返回 error 只用于"连配置都读不出来"这种连检查都没法做的情况。
func Run(configPath string, opt Options) (Report, error) {
	abs, err := filepath.Abs(configPath)
	if err != nil {
		return Report{}, err
	}
	root := filepath.Dir(abs)
	rep := Report{Root: root, Env: map[string]string{
		"go":   runtime.Version(),
		"os":   runtime.GOOS + "/" + runtime.GOARCH,
		"time": time.Now().Format("2006-01-02 15:04:05 -07:00"),
	}}
	if host, herr := os.Hostname(); herr == nil {
		rep.Env["host"] = host
	}

	// 1. 配置体检：直接复用 checks，避免两处判断标准不一致。
	crep := checks.Run(configPath)
	switch {
	case crep.OK && len(crep.Issues) == 0:
		rep.add(Check{Name: "配置文件", Status: StatusOK, Detail: fmt.Sprintf("%d 份文件全部通过", len(crep.Items))})
	case crep.OK:
		rep.add(Check{Name: "配置文件", Status: StatusWarn,
			Detail: fmt.Sprintf("通过，但有 %d 项提醒", crep.Warnings),
			Hint:   "问题清单见「配置检查」卡或 seno config check"})
	default:
		first := ""
		for _, is := range crep.Issues {
			if is.Level == checks.LevelError {
				first = is.File + "：" + is.Detail
				break
			}
		}
		rep.add(Check{Name: "配置文件", Status: StatusFail,
			Detail: fmt.Sprintf("%d 项错误，"+"首个："+first, crep.Errors),
			Hint:   "执行 seno config check 看完整报告"})
	}

	// 2. 配置文件能不能真正加载（体检过了也可能这台机器上路径不对）。
	cfg, cerr := config.Load(configPath)
	if cerr != nil {
		rep.add(Check{Name: "配置加载", Status: StatusFail, Detail: cerr.Error(), Hint: "先修配置，其余检查的结果不可信"})
		return rep, nil
	}

	// 3. 写盘：数据/日志目录各写一个临时文件再删掉。
	//    只 stat 目录不够——只读挂载、满盘、权限错位都表现为"看着在，写不进去"。
	dataDir := filepath.Dir(cfg.Path(cfg.Storage.Path))
	if err := checkWritable(dataDir); err != nil {
		rep.add(Check{Name: "数据目录", Status: StatusFail, Detail: dataDir + "：" + err.Error(), Hint: "检查目录权限与挂载是否为只读"})
	} else {
		rep.add(Check{Name: "数据目录", Status: StatusOK, Detail: dataDir + " 可写"})
	}

	logDir := cfg.Path(cfg.Log.Dir)
	if err := checkWritable(logDir); err != nil {
		rep.add(Check{Name: "日志目录", Status: StatusFail, Detail: logDir + "：" + err.Error(), Hint: "日志写不进去时进程起来也会因为轮转失败退出"})
	} else {
		rep.add(Check{Name: "日志目录", Status: StatusOK, Detail: logDir + " 可写"})
	}

	// 4. 磁盘余量。
	if free, total, err := diskFree(dataDir); err == nil {
		usedPct := 0
		if total > 0 {
			usedPct = int((total - free) * 100 / total)
		}
		detail := fmt.Sprintf("剩余 %s / 共 %s（已用 %d%%）", humanBytes(free), humanBytes(total), usedPct)
		switch {
		case free < 50<<20:
			rep.add(Check{Name: "磁盘空间", Status: StatusFail, Detail: detail, Hint: "低于 50MB 时写库和日志会连续失败"})
		case free < 200<<20:
			rep.add(Check{Name: "磁盘空间", Status: StatusWarn, Detail: detail, Hint: "清理 /opt/seno 下的 seno.bak.* 旧备份"})
		default:
			rep.add(Check{Name: "磁盘空间", Status: StatusOK, Detail: detail})
		}
	} else {
		rep.add(Check{Name: "磁盘空间", Status: StatusSkip, Detail: "本平台不支持"})
	}

	// 5. 内存：1 GB 的小主机上这条最容易变成真问题。
	if avail, total, err := memAvailable(); err == nil {
		detail := fmt.Sprintf("可用 %s / 共 %s", humanBytes(avail), humanBytes(total))
		switch {
		case avail < 40<<20:
			rep.add(Check{Name: "内存", Status: StatusFail, Detail: detail, Hint: "可用内存不足 40MB，TUN 与大规则集会分配失败"})
		case avail < 80<<20:
			rep.add(Check{Name: "内存", Status: StatusWarn, Detail: detail, Hint: "可用内存偏低，可调低 probe.concurrency"})
		default:
			rep.add(Check{Name: "内存", Status: StatusOK, Detail: detail})
		}
	} else {
		rep.add(Check{Name: "内存", Status: StatusSkip, Detail: "本平台不支持"})
	}

	// 6. TUN：Linux 看 /dev/net/tun，Windows 看管理员权限；配置开了却起不来，多半卡在这一步。
	dev, derr := tunDevice()
	switch {
	case !cfg.TUN.Enabled:
		if dev != "" {
			rep.add(Check{Name: "TUN", Status: StatusSkip, Detail: "配置未启用（" + dev + "）"})
		} else {
			rep.add(Check{Name: "TUN", Status: StatusSkip, Detail: "配置未启用"})
		}
	case derr != nil:
		rep.add(Check{Name: "TUN", Status: StatusFail, Detail: "配置已启用，但 " + derr.Error(),
			Hint: "Linux 容器要 --device /dev/net/tun --cap-add NET_ADMIN；Windows 要以管理员身份运行"})
	default:
		rep.add(Check{Name: "TUN", Status: StatusOK, Detail: "配置已启用，" + dev + " 可用"})
	}
	// 环境栏要给人看，不要 dump 内部字段：TUN 只报"开没开、适配器叫什么"。
	if cfg.TUN.Enabled {
		name := cfg.TUN.Name
		if name == "" {
			name = "auto"
		}
		rep.Env["tun"] = "已启用 " + name
	} else {
		rep.Env["tun"] = "未启用"
	}

	// 7. 端口：只有 CLI 场景要查。
	if opt.SkipPorts {
		rep.add(Check{Name: "监听端口", Status: StatusSkip, Detail: "服务运行中，跳过"})
	} else {
		for _, item := range []struct{ name, addr string }{
			{"混合端口", cfg.Listen.Mixed},
			{"API 端口", cfg.Listen.API},
		} {
			if item.addr == "" {
				rep.add(Check{Name: item.name, Status: StatusSkip, Detail: "未配置"})
				continue
			}
			ln, lerr := net.Listen("tcp", item.addr)
			if lerr != nil {
				rep.add(Check{Name: item.name, Status: StatusWarn, Detail: item.addr + "：" + lerr.Error(), Hint: "可能已有 seno 在跑；确认后换端口或先停旧进程"})
				continue
			}
			_ = ln.Close()
			rep.add(Check{Name: item.name, Status: StatusOK, Detail: item.addr + " 可监听"})
		}
	}

	// 8. 节点与来源的规模，纯信息——排查"为什么没有节点"时先看这里。
	rep.Env["dns"] = strings.Join(cfg.DNS.Servers, ",")
	rep.OK = rep.Fails == 0
	return rep, nil
}

// checkWritable 在目录里真正写一次再删掉。
func checkWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建失败: %w", err)
	}
	f, err := os.CreateTemp(dir, ".doctor-*")
	if err != nil {
		return fmt.Errorf("写入失败: %w", err)
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGT"[exp])
}

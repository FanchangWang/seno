// seno 是单进程代理系统。
//
// 阶段六起按"单文件分发"重做命令行：
//   - 不带参数直接启动（`./seno` 等价于 `./seno serve`），默认读同目录下的 ./config/config.yaml；
//   - 监听地址、API 地址、token 可以直接用命令行参数覆盖，不用改配置文件；
//   - 删掉只给开发期用的查询命令（status/nodes/events/explain/probe/route），
//     这些能力已经全部在 Web UI 里，CLI 留着只会让"--help"变成一屏看不懂的东西。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/FanchangWang/seno/internal/app"
	"github.com/FanchangWang/seno/internal/checks"
	"github.com/FanchangWang/seno/internal/doctor"
	"github.com/FanchangWang/seno/internal/version"
)

// errCheckFailed 只用来把 `seno config check` 的退出码定成 1。
// 报告本身已经打给用户看了，main 里不再补一句"错误: ..."。
var errCheckFailed = errors.New("配置检查未通过")

// errDoctorFailed 同理：自检报告已经逐条打过了，只要退出码。
var errDoctorFailed = errors.New("环境自检发现问题")

func main() {
	// 小内存设备默认收紧 GC：1 GB 的小主机上 Go 默认 GOGC=100 需要堆翻倍才回收，
	// 实测基线 RSS 470MB；改成 60 后回到 34MB（audit D-39）。
	// 显式设置了 GOGC 时以环境变量为准。
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(60)
	}

	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	// `seno -h` / `seno --help` 直接打总用法。不能落到 serve 的 flag 解析里——
	// 那样只会打一段 "flag provided but not defined: -h" 的报错，等于没有 help。
	// -v / --version 同理：不认的话会被当成 serve 的未知参数。
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help", "-help", "help":
			usage()
			return
		case "-v", "--version", "-version":
			printVersion()
			return
		}
	}

	var err error
	switch cmd {
	case "serve":
		err = cmdServe(args)
	case "version":
		printVersion()
	case "collect":
		err = cmdCollect(args)
	case "import":
		err = cmdImport(args)
	case "geo":
		err = cmdGeo(args)
	case "prune":
		err = cmdPrune(args)
	case "config":
		err = cmdConfig(args)
	case "doctor":
		err = cmdDoctor(args)
	case "-h", "--help", "help":
		usage()
	default:
		usage()
		err = fmt.Errorf("未知子命令 %q", cmd)
	}
	if err != nil {
		// 子命令里 -h 会让 flag 包返回 ErrHelp 并已经打过用法，不该再当成错误。
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		// 检查报告的退出码靠它表达，报告已经打印过，不再补一行错误。
		if errors.Is(err, errCheckFailed) || errors.Is(err, errDoctorFailed) {
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

// printVersion 输出一行能直接贴进 issue 的版本信息：
// 版本、Go 工具链、目标平台，排查"是不是编错了架构"时最省事。
func printVersion() {
	fmt.Printf("seno %s  %s %s/%s\n", version.Version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
}

func usage() {
	fmt.Fprintf(os.Stderr, `seno %s - 检测驱动选路的代理系统

用法:
  seno                       启动主进程（等同 seno serve）
  seno serve [参数]           启动主进程
      -config <目录>          配置目录（默认：二进制同目录的 config/，
                              找不到再用当前目录的 ./config/）
      -api <地址>             Web UI 监听（如 0.0.0.0:9090；不填用配置里的）
  seno collect [-source id]  拉取来源并合并节点
  seno import <本地文件|URL>  导入 clash 配置或 raw URI
  seno config check          体检配置（不发网络请求、不启动服务），有错退出码 1
      -config <目录>          配置目录（默认同 serve）
      -json                   输出 JSON，给脚本用
  seno doctor                自检运行环境（配置/目录/磁盘/内存/TUN/端口），有问题退出码 1
      -config <目录>          配置目录（默认同 serve）
      -json                   输出 JSON，给脚本用
  seno geo [-force]          下载 geosite/geoip 数据
  seno prune [-days 7]       清理过期的 orphan 节点
  seno version               版本（也可用 -v / --version）
  seno -h                    本页

目录约定（单文件分发，安装根默认是二进制所在目录）：
  seno                     二进制
  config/config.yaml       主配置
  config/rules/            targets.yaml / rules.yaml / rulesets.yaml
  config/sources/          sources.yaml（节点来源）
  config/data/             数据库、geo 数据、节点缓存（自动创建）
  config/logs/ tmp/        轮转日志与来源临时目录（自动创建）

示例：
  /opt/seno/seno
  /opt/seno/config/{config.yaml, rules/, sources/, data/, logs/, tmp/}

启动不需要指定路径：./seno 会读同目录的 config/config.yaml；
换位置启动时用 seno serve -config /path/to/config 显式指定（配置目录）。
`, version.Version)
}

// defaultConfigDir 决定默认用哪个配置目录。
//
// 单文件分发要求"二进制放哪、配置就跟到哪"，所以先看可执行文件同级的 config/，
// 没有才退回当前目录的 ./config（开发时在仓库根直接 go run 用得上）。
func defaultConfigDir() string {
	if exe, err := os.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(exe), "config"); dirExists(p) {
			return p
		}
	}
	return "config"
}

// resolveConfigPath 把 -config 的入参统一成配置文件路径：给目录就取目录里的
// config.yaml，给 .yaml/.yml 文件就直接用——从别的机器拷单文件配置过来也能跑。
func resolveConfigPath(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return filepath.Join(defaultConfigDir(), "config.yaml")
	}
	if st, err := os.Stat(v); err == nil && st.IsDir() {
		return filepath.Join(v, "config.yaml")
	}
	switch strings.ToLower(filepath.Ext(v)) {
	case ".yaml", ".yml":
		return v
	}
	return filepath.Join(v, "config.yaml")
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.Usage = usage
	cfgFlag := fs.String("config", defaultConfigDir(), "配置目录（含 config.yaml、rules/、sources/、data/）")
	apiAddr := fs.String("api", "", "Web UI 监听地址（不填就用配置里的）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return app.Run(context.Background(), app.Options{
		ConfigPath: resolveConfigPath(*cfgFlag),
		API:        *apiAddr,
	})
}

func cmdCollect(args []string) error {
	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	fs.Usage = usage
	cfgFlag := fs.String("config", defaultConfigDir(), "配置目录（含 config.yaml）")
	srcPath := fs.String("sources", "", "来源配置路径（默认 <配置目录>/sources/sources.yaml）")
	only := fs.String("source", "", "只跑指定来源 id（即使 enabled=false）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return app.Collect(context.Background(), app.CollectOptions{
		ConfigPath: resolveConfigPath(*cfgFlag), SourcesPath: *srcPath, Only: *only,
	})
}

func cmdImport(args []string) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.Usage = usage
	cfgFlag := fs.String("config", defaultConfigDir(), "配置目录（含 config.yaml）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("用法: seno import <本地文件|URL>")
	}
	return app.Import(context.Background(), resolveConfigPath(*cfgFlag), fs.Arg(0))
}

// cmdGeo 下载 geosite/geoip 数据。缺失时 serve 启动也会自动补，
// 这个命令主要用于手动刷新或排查下载问题。
func cmdGeo(args []string) error {
	fs := flag.NewFlagSet("geo", flag.ContinueOnError)
	fs.Usage = usage
	cfgFlag := fs.String("config", defaultConfigDir(), "配置目录（含 config.yaml）")
	setsPath := fs.String("rulesets", "", "数据源配置路径（默认 <配置目录>/rules/rulesets.yaml）")
	dataDir := fs.String("data", "", "数据输出目录（默认 <配置目录>/data）")
	force := fs.Bool("force", false, "已存在也重新下载")
	if err := fs.Parse(args); err != nil {
		return err
	}
	wrote, err := app.UpdateGeo(context.Background(), app.GeoOptions{
		ConfigPath: resolveConfigPath(*cfgFlag), RuleSetsPath: *setsPath, DataDir: *dataDir, Force: *force,
	})
	if len(wrote) > 0 {
		fmt.Printf("已更新: %s\n", strings.Join(wrote, ", "))
	} else if err == nil {
		fmt.Println("数据已存在，未下载。需要强制刷新加 -force。")
	}
	return err
}

func cmdPrune(args []string) error {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	fs.Usage = usage
	cfgFlag := fs.String("config", defaultConfigDir(), "配置目录（含 config.yaml）")
	days := fs.Int("days", 7, "orphan 保留天数")
	if err := fs.Parse(args); err != nil {
		return err
	}
	n, err := app.PruneOrphans(context.Background(), resolveConfigPath(*cfgFlag), time.Duration(*days)*24*time.Hour)
	if err != nil {
		return err
	}
	fmt.Printf("已删除 %d 个过期 orphan 节点\n", n)
	return nil
}

// cmdConfig 是配置相关子命令的入口，目前只有 check。
func cmdConfig(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("用法: seno config check [-config <路径>] [-json]")
	}
	switch args[0] {
	case "check":
		return cmdConfigCheck(args[1:])
	case "-h", "--help", "-help", "help":
		usage()
		return nil
	default:
		return fmt.Errorf("未知 config 子命令 %q（支持：check）", args[0])
	}
}

// cmdConfigCheck 体检配置并打印报告。有错误时返回 errCheckFailed，
// main 会把退出码定成 1，方便 install.sh / CI 直接判断。
func cmdConfigCheck(args []string) error {
	fs := flag.NewFlagSet("config check", flag.ContinueOnError)
	fs.Usage = usage
	cfgFlag := fs.String("config", defaultConfigDir(), "配置目录（含 config.yaml）")
	asJSON := fs.Bool("json", false, "输出 JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	rep := checks.Run(resolveConfigPath(*cfgFlag))
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return err
		}
	} else {
		fmt.Printf("配置检查 %s\n", rep.Root)
		for _, it := range rep.Items {
			status := "OK  "
			if !it.OK {
				status = "FAIL"
			}
			line := fmt.Sprintf("  %-22s %s", it.File, status)
			if it.Detail != "" {
				line += "  " + it.Detail
			}
			fmt.Println(line)
		}
		for _, is := range rep.Issues {
			label := "提醒"
			if is.Level == checks.LevelError {
				label = "错误"
			}
			fmt.Printf("  [%s] %s：%s\n", label, is.File, is.Detail)
		}
		if rep.OK {
			fmt.Printf("结论：通过（%d 项提醒）\n", rep.Warnings)
		} else {
			fmt.Printf("结论：%d 项错误，%d 项提醒\n", rep.Errors, rep.Warnings)
		}
	}
	if !rep.OK {
		return errCheckFailed
	}
	return nil
}

// cmdDoctor 自检运行环境：配置、目录、磁盘、内存、TUN、端口。
// 与 `config check` 的区别是它看"这台机器能不能跑"，还会真写一次临时文件。
func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.Usage = usage
	cfgFlag := fs.String("config", defaultConfigDir(), "配置目录（含 config.yaml）")
	asJSON := fs.Bool("json", false, "输出 JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	rep, err := doctor.Run(resolveConfigPath(*cfgFlag), doctor.Options{})
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return err
		}
	} else {
		fmt.Printf("环境自检 %s\n", rep.Root)
		for _, c := range rep.Checks {
			mark := map[string]string{
				doctor.StatusOK:   "OK  ",
				doctor.StatusWarn: "WARN",
				doctor.StatusFail: "FAIL",
				doctor.StatusSkip: "SKIP",
			}[c.Status]
			fmt.Printf("  【%s】 %s  %s\n", c.Name, mark, c.Detail)
			if c.Hint != "" {
				fmt.Printf("        → %s\n", c.Hint)
			}
		}
		fmt.Printf("结论：%d 项问题，%d 项提醒\n", rep.Fails, rep.Warns)
	}
	if !rep.OK {
		return errDoctorFailed
	}
	return nil
}

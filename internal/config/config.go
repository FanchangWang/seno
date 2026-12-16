package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration 让 YAML 里可以直接写 "10s" / "7d" 之外的 Go 时间串。
// 注意：YAML 原生不支持 time.Duration，必须自定义解析。
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	return d.parse(s)
}

func (d *Duration) parse(s string) error {
	if s == "" {
		*d = 0
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	*d = Duration(v)
	return nil
}

// MarshalJSON / UnmarshalJSON 让 Web UI 拿到的是 "10m" 这样的字符串，
// 而不是裸的纳秒数（1800000000000 人眼没法判断，填错也不报错）。
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(tidyDur(time.Duration(d)))
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		return d.parse(s)
	}
	// 兼容直接给纳秒数的调用方。
	var n int64
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*d = Duration(n)
	return nil
}

// MarshalYAML 让写回的配置与手写的一致（"3s" 而不是纳秒整数）。
func (d Duration) MarshalYAML() (any, error) { return tidyDur(time.Duration(d)), nil }

// tidyDur 把 Go 的 "10m0s" / "1h0m0s" 化简成 "10m" / "1h"。
func tidyDur(t time.Duration) string {
	s := t.String()
	// "10m0s" → "10m"，"1h0m0s" → "1h"；"3s"、"500ms"、"1m30s" 不动。
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// Std 返回标准库的 time.Duration。
func (d Duration) Std() time.Duration { return time.Duration(d) }

type Config struct {
	// Root 是配置文件所在目录（默认 ./config）。规则、目标、来源都放在它下面，
	// 运行期数据（data/、logs/、tmp/）也落在它下面：分发时只有一个 seno 二进制 + 一个
	// config 目录，备份、迁移、删库都只需要动这一个目录。
	Root string `yaml:"-" json:"-"`
	// Version 以下为配置文件里的字段。
	Version int     `yaml:"version" json:"version"`
	Listen  Listen  `yaml:"listen" json:"listen"`
	DNS     DNS     `yaml:"dns" json:"dns"`
	TUN     TUN     `yaml:"tun" json:"tun"`
	Probe   Probe   `yaml:"probe" json:"probe"`
	Runtime Runtime `yaml:"runtime" json:"runtime"`
	Log     Log     `yaml:"log" json:"log"`
	Storage Storage `yaml:"storage" json:"storage"`
	Fetch   Fetch   `yaml:"fetch" json:"fetch"`
}

// Fetch 是所有对外下载的公共设置。
type Fetch struct {
	// GitHubMirror 是 GitHub 加速前缀，形如 https://gh-proxy.org
	// 实际请求为 <前缀>/<原始完整 URL>；留空表示直连。
	// 环境变量 SENO_GITHUB_MIRROR 优先于配置文件。
	GitHubMirror string `yaml:"github_mirror" json:"github_mirror"`
}

type Listen struct {
	Mixed    string `yaml:"mixed" json:"mixed"`
	API      string `yaml:"api" json:"api"`
	APIToken string `yaml:"api_token" json:"api_token"`
}

type DNS struct {
	EnableIPv6  bool     `yaml:"enable_ipv6" json:"enable_ipv6"`
	Servers     []string `yaml:"servers" json:"servers"`
	Timeout     Duration `yaml:"timeout" json:"timeout"`
	FakeIPRange string   `yaml:"fake_ip_range" json:"fake_ip_range"`
	// Listen 为空表示不启动 DNS 监听；TUN 模式下留空会自动监听本机出口 IP:53，
	// 也可显式写 0.0.0.0:53 / 192.168.1.10:53。客户端把 DNS 指向该地址即可。
	Listen string `yaml:"listen" json:"listen"`
}

type TUN struct {
	Enabled         bool   `yaml:"enabled" json:"enabled"`
	Name            string `yaml:"name" json:"name"`
	Address         string `yaml:"address,omitempty" json:"address,omitempty"`
	Address6        string `yaml:"address6,omitempty" json:"address6,omitempty"`
	MTU             int    `yaml:"mtu" json:"mtu"`
	AutoRoute       bool   `yaml:"auto_route" json:"auto_route"`
	Stack           string `yaml:"stack,omitempty" json:"stack,omitempty"`
	DirectInterface string `yaml:"direct_interface" json:"direct_interface"`
	DirectMark      int    `yaml:"direct_mark" json:"direct_mark"`
}

type Probe struct {
	DefaultInterval   Duration `yaml:"default_interval" json:"default_interval"`
	Concurrency       int      `yaml:"concurrency" json:"concurrency"`
	MaxPathsPerTarget int      `yaml:"max_paths_per_target" json:"max_paths_per_target"`
	MaxBytes          ByteSize `yaml:"max_bytes" json:"max_bytes"`
	Timeout           Duration `yaml:"timeout" json:"timeout"`
	StaleAfter        Duration `yaml:"stale_after" json:"stale_after"`
}

type Runtime struct {
	DialRetry       int      `yaml:"dial_retry" json:"dial_retry"`
	BreakerFailures int      `yaml:"breaker_failures" json:"breaker_failures"`
	BreakerCooldown Duration `yaml:"breaker_cooldown" json:"breaker_cooldown"`
}

type Log struct {
	Level     string `yaml:"level" json:"level"`
	MaxSizeMB int    `yaml:"max_size_mb" json:"max_size_mb"`
	MaxFiles  int    `yaml:"max_files" json:"max_files"`
	Dir       string `yaml:"dir" json:"dir"`
	// Access 控制是否每条连接打一行访问日志（host / 规则 / 目标 / 节点 / 耗时）。
	// 关闭时只在节点发生变化时记录，日志更安静。
	Access bool `yaml:"access" json:"access"`
	// Console 为 true 时日志同时输出到标准错误，前台运行 `seno serve` 能直接看到。
	Console bool `yaml:"console" json:"console"`
}

type Storage struct {
	Path          string `yaml:"path" json:"path"`
	RetentionDays int    `yaml:"retention_days" json:"retention_days"`
}

// Default 返回与需求文档 3.8 一致的默认值。
func Default() *Config {
	return &Config{
		Version: 1,
		Listen: Listen{
			Mixed: "0.0.0.0:7890",
			API:   "127.0.0.1:9090",
		},
		DNS: DNS{
			EnableIPv6:  false,
			Servers:     []string{"223.5.5.5", "119.29.29.29"},
			Timeout:     Duration(3 * time.Second),
			FakeIPRange: "198.18.0.0/16",
		},
		TUN: TUN{
			Enabled:         false,
			Name:            "seno0",
			MTU:             1500,
			AutoRoute:       true,
			DirectInterface: "auto",
			DirectMark:      0x2333,
		},
		Probe: Probe{
			DefaultInterval:   Duration(10 * time.Minute),
			Concurrency:       4,
			MaxPathsPerTarget: 64,
			MaxBytes:          ByteSize(5 << 20),
			Timeout:           Duration(30 * time.Second),
			StaleAfter:        Duration(30 * time.Minute),
		},
		Runtime: Runtime{
			DialRetry:       2,
			BreakerFailures: 3,
			BreakerCooldown: Duration(10 * time.Minute),
		},
		Log: Log{
			Level:     "info",
			MaxSizeMB: 10,
			MaxFiles:  3,
			Dir:       "logs",
			Access:    true,
			Console:   true,
		},
		Storage: Storage{
			Path:          "data/seno.db",
			RetentionDays: 7,
		},
	}
}

// Load 读取配置文件；文件不存在时返回错误，调用方决定是否使用默认值。
// 未出现在文件里的字段保留默认值（YAML 覆盖语义），不会因为少写一段就变成零值。
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if abs, err := filepath.Abs(path); err == nil {
		cfg.Root = filepath.Dir(abs)
	}

	if v := strings.TrimSpace(os.Getenv("SENO_GITHUB_MIRROR")); v != "" {
		cfg.Fetch.GitHubMirror = v
	}
	return cfg, nil
}

// Parse 解析一份配置文本并校验。未知字段直接报错——写错一个键名时，
// 与其静默忽略让进程带着默认值跑起来，不如当场告诉用户。
func Parse(raw []byte) (*Config, error) {
	cfg := Default()
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && err != io.EOF {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid: %w", err)
	}
	return cfg, nil
}

// Path 把配置目录（config/）下的相对路径解析成实际路径，用于 rules/、sources/。
// 绝对路径原样返回；Root 未设置（例如直接用 Default() 构造）时也原样返回。
func (c *Config) Path(rel string) string {
	return joinRoot(c.Root, rel)
}

// Data 把运行期数据路径（data/、logs/、tmp/）解析成实际路径。
// 与 Path 同一根：都相对配置文件所在目录，所以 data/seno.db 就是 config/data/seno.db。
// 名字保留是为了让调用处一眼看出"这是运行期数据，不是配置"。
func (c *Config) Data(rel string) string {
	return joinRoot(c.Root, rel)
}

func joinRoot(root, rel string) string {
	if rel == "" || filepath.IsAbs(rel) {
		return rel
	}
	if root == "" {
		return rel
	}
	return filepath.Join(root, rel)
}

var ifaceName = regexp.MustCompile(`^[a-zA-Z0-9_.:-]+$`)

func (c *Config) Validate() error {
	if c.Version != 1 {
		return fmt.Errorf("unsupported config version %d", c.Version)
	}
	if err := validHostPort("listen.mixed", c.Listen.Mixed); err != nil {
		return err
	}
	if err := validHostPort("listen.api", c.Listen.API); err != nil {
		return err
	}
	// 面板监听在非回环地址却不设 token 是允许的：不少人是家里局域网自用。
	// 这种情况启动时打 WARN、面板侧栏常驻提示；真正危险的公网来源由 API 层按来路拒绝。
	// 这里以前是硬报错，等于把"局域网免 token"这个用法彻底堵死。
	// fake-ip 不是"随便填个网段就行"：/0 会让每一个目标 IP 都被当成假地址，
	// 整个选路当场错乱；/31、/32 又没有可用地址。限定成 IPv4 的 /16-/30。
	if p, err := netip.ParsePrefix(c.DNS.FakeIPRange); err != nil {
		return fmt.Errorf("dns.fake_ip_range: %w", err)
	} else if !p.Addr().Is4() {
		return fmt.Errorf("dns.fake_ip_range 必须是 IPv4 网段，如 198.18.0.0/16")
	} else if ones := p.Bits(); ones < 16 || ones > 30 {
		return fmt.Errorf("dns.fake_ip_range 的掩码必须在 /16-/30 之间，如 198.18.0.0/16")
	}
	if len(c.DNS.Servers) == 0 {
		return fmt.Errorf("dns.servers 不能为空")
	}
	if c.DNS.Timeout.Std() <= 0 {
		// 0 会让上游查询的 deadline 立刻过期，所有解析都超时，只在页面上看到"没有 DNS"。
		return fmt.Errorf("dns.timeout 必须 > 0")
	}
	for _, s := range c.DNS.Servers {
		if net.ParseIP(s) == nil {
			return fmt.Errorf("dns.servers 含非法地址 %q（只支持 IP，不支持 DoH URL）", s)
		}
	}
	if c.TUN.MTU < 576 || c.TUN.MTU > 9000 {
		return fmt.Errorf("tun.mtu 超出范围 576-9000")
	}
	if c.TUN.Enabled && !ifaceName.MatchString(c.TUN.Name) {
		return fmt.Errorf("tun.name 含非法字符")
	}
	// armv7 上 int 是 32 位，直接和 0xffffffff 比较会在编译期溢出，先转 int64。
	if c.TUN.DirectMark != 0 && (c.TUN.DirectMark < 1 || int64(c.TUN.DirectMark) > int64(math.MaxUint32)) {
		return fmt.Errorf("tun.direct_mark 超出范围")
	}
	if c.Probe.Concurrency < 1 || c.Probe.Concurrency > 8 {
		return fmt.Errorf("probe.concurrency 必须在 1-8 之间")
	}
	if c.Probe.MaxPathsPerTarget < 1 {
		return fmt.Errorf("probe.max_paths_per_target 必须 >= 1")
	}
	if c.Probe.MaxBytes <= 0 {
		return fmt.Errorf("probe.max_bytes 必须 > 0")
	}
	if c.Probe.Timeout.Std() <= 0 {
		return fmt.Errorf("probe.timeout 必须 > 0")
	}
	if c.Runtime.DialRetry < 0 {
		return fmt.Errorf("runtime.dial_retry 不能为负")
	}
	if c.Log.MaxSizeMB <= 0 || c.Log.MaxFiles <= 0 {
		return fmt.Errorf("log.max_size_mb 与 log.max_files 必须 > 0")
	}
	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log.level 只支持 debug/info/warn/error")
	}
	if c.Storage.RetentionDays <= 0 {
		return fmt.Errorf("storage.retention_days 必须 > 0")
	}
	if c.Storage.Path == "" {
		return fmt.Errorf("storage.path 不能为空")
	}
	if m := strings.TrimSpace(c.Fetch.GitHubMirror); m != "" {
		u, err := url.Parse(m)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("fetch.github_mirror 必须是 http(s) 前缀，如 https://gh-proxy.org")
		}
	}
	return nil
}

func validHostPort(field, s string) error {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	if port == "" {
		return fmt.Errorf("%s: 缺少端口", field)
	}
	if host != "" && net.ParseIP(host) == nil {
		return fmt.Errorf("%s: 主机部分必须是 IP，当前 %q", field, host)
	}
	return nil
}

// IsLoopbackListen 判断某个监听地址是否只在本机可达（主机部分是回环地址）。
// 空字符串按"未知"处理成回环：宁可少提示一次风险，也不要在面板上吓人一跳。
func IsLoopbackListen(addr string) bool {
	if addr == "" {
		return true
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

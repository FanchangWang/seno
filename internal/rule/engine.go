package rule

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Options 是规则引擎的装配输入。
type Options struct {
	RulesPath    string
	TargetsPath  string
	RuleSetsPath string
	DataDir      string // geosite.dat / geoip.dat 所在目录
	Log          *slog.Logger

	DNSServers    []string
	DNSEnableIPv6 bool
	ResolveTo     time.Duration // 按需解析超时，0 用 800ms
}

// Decision 是一条连接经规则匹配后的结果。
//
// Action 为 direct 时 Direct=true，不进选路；否则按 Target 交给选路模块。
type Decision struct {
	Rule       string `json:"rule"`
	Action     string `json:"action"`
	Matched    string `json:"matched,omitempty"`
	Direct     bool   `json:"direct"`
	Target     string `json:"target,omitempty"`
	Host       string `json:"host,omitempty"`
	IP         string `json:"ip,omitempty"`
	ResolvedIP string `json:"resolved_ip,omitempty"`
	ResolveMS  int64  `json:"resolve_ms,omitempty"`

	// 目标还有探测数据时才有意义，由选路模块填充；这里保留原因码。
	Fallback string `json:"fallback,omitempty"`
}

// compiledRule 是规则加上预编译的域名集合。
type compiledRule struct {
	cfg      Rule
	matchSet *DomainSet // domain / domain_list；geosite 走共享集合
	ipSet    *IPList    // ip_cidr
	target   *Target
}

// engineData 是一次编译的完整结果，整体替换、不再原地修改。
// 这样连接热路径可以无锁读取，保存规则时只换指针。
type engineData struct {
	rules   []compiledRule
	targets map[string]*Target
	geosite map[string]*DomainSet
	geoip   map[string]*IPList
}

// Engine 持有规则、目标与规则集数据，提供纯匹配能力（不含选路与探测）。
//
// data 用 atomic.Pointer 整体替换，支持"保存即生效"；res 由 mu 保护，
// 因为 DNS 服务器改动也要热更新。
type Engine struct {
	mu   sync.RWMutex
	opts Options
	res  *Resolver
	dial func(ctx context.Context, network, addr string) (net.Conn, error)

	data atomic.Pointer[engineData]
	log  *slog.Logger
}

// New 加载并校验规则文件，物化被引用到的规则集。
//
// 任何一个文件缺失都返回错误：规则决定代理行为，不能静默用空规则跑。
// 规则集（.dat）缺失只告警，引用它的规则视为不匹配（需求 3.3 容错第 2 条）。
func New(opts Options) (*Engine, error) {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.ResolveTo <= 0 {
		opts.ResolveTo = 800 * time.Millisecond
	}
	e := &Engine{opts: opts, log: opts.Log}
	data, err := buildData(opts, opts.Log)
	if err != nil {
		return nil, err
	}
	e.data.Store(data)
	e.res = NewResolver(opts.DNSServers, opts.DNSEnableIPv6, opts.ResolveTo)
	return e, nil
}

// buildData 读取并编译规则、目标与规则集，返回一份不可变快照。
func buildData(opts Options, log *slog.Logger) (*engineData, error) {
	tf, err := LoadTargets(opts.TargetsPath)
	if err != nil {
		return nil, err
	}
	targets, err := validateTargets(tf)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", opts.TargetsPath, err)
	}
	rf, err := LoadRules(opts.RulesPath)
	if err != nil {
		return nil, err
	}
	if err := validateRules(rf, targets); err != nil {
		return nil, fmt.Errorf("%s: %w", opts.RulesPath, err)
	}
	rs, err := LoadRuleSets(opts.RuleSetsPath)
	if err != nil {
		return nil, err
	}
	_ = rs // 规则集文件决定 geo 分类的元信息，不再参与匹配

	d := &engineData{
		targets: targets,
		geosite: map[string]*DomainSet{}, geoip: map[string]*IPList{},
	}

	// 编译规则，同时收集需要的规则集。
	var siteWant GeoSiteWant = map[string]string{}
	ipWant := GeoIPWant{}
	for _, r := range rf.Rules {
		cr := compiledRule{cfg: r}
		if r.Match != nil {
			switch r.Match.Type {
			case "domain", "domain_list":
				// 两种写法都按域名集合处理：域名列表天然支持一个或多个。
				cr.matchSet = &DomainSet{}
				for _, dom := range r.Match.Value {
					if !cr.matchSet.Add(dom) {
						return nil, fmt.Errorf("规则 %s: 非法域名 %q", r.Name, dom)
					}
				}
				cr.matchSet.Finalize()
			case "geosite":
				// 一个规则可以引用多个分类（UI 的勾选式多选），全部需要物化。
				for _, name := range r.Match.Value {
					siteWant[name] = ""
				}
			case "geoip":
				for _, name := range r.Match.Value {
					ipWant[name] = true
				}
			case "ip_cidr":
				set := &IPList{}
				for _, c := range r.Match.Value {
					if !set.AddCIDR(c) {
						return nil, fmt.Errorf("规则 %s: 非法 CIDR %q", r.Name, c)
					}
				}
				set.Finalize()
				cr.ipSet = set
			}
		}
		if !ReservedAction(r.Action) && r.Action != ActionDirect {
			cr.target = targets[r.Action]
		}
		d.rules = append(d.rules, cr)
	}

	// 内置 private 集合：不从 dat 读取。
	d.geosite["private"] = privateDomains()
	d.geoip["private"] = privateIPs()
	delete(siteWant, "private")
	delete(ipWant, "private")

	if len(siteWant) > 0 {
		path := filepath.Join(opts.DataDir, "geosite.dat")
		got, err := ParseGeoSite(path, siteWant)
		if err != nil {
			log.Warn("geosite 加载失败，引用它的规则将不匹配", "path", path, "err", err)
		} else {
			for k, v := range got {
				d.geosite[k] = v
			}
			// 分类名写错（比如把 apple@cn 写成 apple-cn）时 dat 里根本没有这个 code，
			// 拿到的就是空集合，规则静默永不命中。这种"看起来配了、实际没生效"最难查，
			// 所以逐个点名报出来。
			var miss []string
			for name := range siteWant {
				if set, ok := got[name]; !ok || set.Empty() {
					miss = append(miss, name)
				}
			}
			if len(miss) > 0 {
				sort.Strings(miss)
				log.Warn("geosite 分类不存在或为空，引用它的规则不会命中", "names", strings.Join(miss, ", "))
			}
		}
	}
	if len(ipWant) > 0 {
		path := filepath.Join(opts.DataDir, "geoip.dat")
		got, err := ParseGeoIP(path, ipWant)
		if err != nil {
			log.Warn("geoip 加载失败，引用它的规则将不匹配", "path", path, "err", err)
		} else {
			for k, v := range got {
				d.geoip[k] = v
			}
		}
	}
	return d, nil
}

// Reload 重新读取规则、目标并整体替换快照。失败时保留旧版本，返回错误。
func (e *Engine) Reload() error {
	e.mu.RLock()
	opts := e.opts
	e.mu.RUnlock()
	data, err := buildData(opts, e.log)
	if err != nil {
		return err
	}
	e.data.Store(data)
	e.log.Info("规则已热更新", "rules", len(data.rules), "targets", len(data.targets))
	return nil
}

// SetOptions 更新装配参数（路径、DNS 等）。DNS 相关项变化时重建解析器。
func (e *Engine) SetOptions(opts Options) {
	if opts.Log == nil {
		opts.Log = e.log
	}
	if opts.ResolveTo <= 0 {
		opts.ResolveTo = 800 * time.Millisecond
	}
	e.mu.Lock()
	old := e.opts
	e.opts = opts
	e.log = opts.Log
	needResolver := !sameStrings(old.DNSServers, opts.DNSServers) ||
		old.DNSEnableIPv6 != opts.DNSEnableIPv6 || old.ResolveTo != opts.ResolveTo ||
		e.res == nil
	if needResolver {
		r := NewResolver(opts.DNSServers, opts.DNSEnableIPv6, opts.ResolveTo)
		if e.dial != nil {
			r.SetDial(e.dial)
		}
		e.res = r
	}
	e.mu.Unlock()
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Resolve 用配置里的 DNS 服务器解析域名，供直连拨号复用（需求 7.1）。
func (e *Engine) Resolve(ctx context.Context, host string) (netip.Addr, error) {
	e.mu.RLock()
	r := e.res
	e.mu.RUnlock()
	if r == nil {
		return netip.Addr{}, fmt.Errorf("解析器未初始化")
	}
	return r.Resolve(ctx, host)
}

// SetResolverDial 给 DNS 查询注入底层拨号器（TUN 场景需要绕开自己）。
func (e *Engine) SetResolverDial(fn func(ctx context.Context, network, addr string) (net.Conn, error)) {
	e.mu.Lock()
	e.dial = fn
	if e.res != nil {
		e.res.SetDial(fn)
	}
	e.mu.Unlock()
}

// Targets 返回目标表的只读视图（选路与 API 使用）。
func (e *Engine) Targets() map[string]*Target {
	d := e.data.Load()
	if d == nil {
		return map[string]*Target{}
	}
	return d.targets
}

// RuleCount 返回规则条数。
func (e *Engine) RuleCount() int {
	if d := e.data.Load(); d != nil {
		return len(d.rules)
	}
	return 0
}

// SetCount 返回已物化的 geosite / geoip 集合数。
func (e *Engine) SetCount() (site, ip int) {
	d := e.data.Load()
	if d == nil {
		return 0, 0
	}
	return len(d.geosite), len(d.geoip)
}

// Decision 对一条连接目标做规则匹配。
//
// host 可以是域名或 IP 字面量；ip 在已知真实 IP 时传入（例如直连 IP 目标）。
// 返回的 Decision 一定非 nil（最后一条 final 兜底），error 只用于所有规则都不匹配且没有 final 的情况。
func (e *Engine) Decision(ctx context.Context, host string, ip netip.Addr) (*Decision, error) {
	d := e.data.Load()
	if d == nil {
		return nil, fmt.Errorf("规则未加载")
	}
	e.mu.RLock()
	res := e.res
	e.mu.RUnlock()
	return d.decide(ctx, res, e.log, host, ip)
}

func (d *engineData) decide(ctx context.Context, res *Resolver, log *slog.Logger, host string, ip netip.Addr) (*Decision, error) {
	host = NormalizeHost(host)
	if !ip.IsValid() && host != "" {
		if a, err := netip.ParseAddr(host); err == nil {
			ip = a
			host = ""
		}
	}
	dec := &Decision{Host: host}
	if ip.IsValid() {
		dec.IP = ip.String()
	}

	for _, cr := range d.rules {
		r := cr.cfg
		if r.Match == nil {
			// 校验已经拒掉省略 match 的规则；这里跳过只是不让坏数据打成 panic。
			continue
		}
		matched := false
		how := ""
		switch {
		case r.Match.Type == "final":
			matched, how = true, "final"
		case r.Match.Type == "geosite":
			// 多选分类之间是 OR：任一分类命中即算命中。
			for _, name := range r.Match.Value {
				set := d.geosite[name]
				if set != nil && host != "" && set.Match(host) {
					matched, how = true, "geosite:"+name
					break
				}
			}
		case r.Match.Type == "domain", r.Match.Type == "domain_list":
			if cr.matchSet != nil && host != "" && cr.matchSet.Match(host) {
				matched, how = true, "domain"
			}
		case r.Match.Type == "geoip":
			sets := make([]*IPList, 0, len(r.Match.Value))
			for _, name := range r.Match.Value {
				sets = append(sets, d.geoip[name])
			}
			ok, resolved, ms := d.matchIPSets(ctx, res, log, sets, host, ip, r.Match.Resolve)
			if ok {
				matched, how = true, "geoip:"+strings.Join(r.Match.Value, ",")
			}
			if resolved != "" {
				dec.ResolvedIP, dec.ResolveMS = resolved, ms
			}
		case r.Match.Type == "ip_cidr":
			ok, resolved, ms := d.matchIPSets(ctx, res, log, []*IPList{cr.ipSet}, host, ip, r.Match.Resolve)
			if ok {
				matched, how = true, "ip_cidr"
			}
			if resolved != "" {
				dec.ResolvedIP, dec.ResolveMS = resolved, ms
			}
		}
		if !matched {
			continue
		}
		dec.Rule, dec.Action, dec.Matched = r.Name, NormalizeAction(r.Action), how
		if cr.target != nil {
			dec.Target = cr.target.Name
		} else if r.Action == ActionDirect {
			dec.Direct = true
		} else {
			dec.Target = DefaultTarget
		}
		return dec, nil
	}
	return nil, fmt.Errorf("没有规则匹配 %q 且缺少 final", host)
}

// matchIPSets 是 matchIP 的多集合版本：多个 geosite/geoip 分类之间取并集，
// 解析只做一次，避免一条规则里勾了几个分类就解析几遍。
func (d *engineData) matchIPSets(ctx context.Context, res *Resolver, log *slog.Logger,
	sets []*IPList, host string, ip netip.Addr, resolve *bool) (bool, string, int64) {
	any := false
	for _, s := range sets {
		if s != nil {
			any = true
			break
		}
	}
	if !any {
		return false, "", 0
	}
	if ip.IsValid() {
		for _, s := range sets {
			if s != nil && s.Match(ip) {
				return true, "", 0
			}
		}
		return false, "", 0
	}
	if host == "" || resolve == nil || !*resolve || res == nil {
		return false, "", 0
	}
	start := time.Now()
	a, err := res.Resolve(ctx, host)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		log.Debug("按需解析失败，视为不匹配", "host", host, "err", err, "ms", ms)
		return false, "", ms
	}
	for _, s := range sets {
		if s != nil && s.Match(a) {
			return true, a.String(), ms
		}
	}
	return false, a.String(), ms
}

// Close 释放解析器缓存。
func (e *Engine) Close() {
	e.mu.Lock()
	if e.res != nil {
		e.res.Close()
	}
	e.mu.Unlock()
}

// privateDomains 是内置 private 集合（3.3）。
func privateDomains() *DomainSet {
	d := &DomainSet{}
	for _, p := range []string{
		"localhost", "*.local", "*.lan", "*.home.arpa", "*.internal",
		"*.localdomain", "*.intranet", "*.private",
	} {
		d.Add(p)
	}
	d.Add("full:localhost.localdomain")
	d.Finalize()
	return d
}

func privateIPs() *IPList {
	l := &IPList{}
	for _, c := range []string{
		"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
		"169.254.0.0/16", "100.64.0.0/10", "0.0.0.0/8",
		"::1/128", "fc00::/7", "fe80::/10",
	} {
		l.AddCIDR(c)
	}
	l.Finalize()
	return l
}

// EnsureData 返回 dat 文件是否存在，供状态展示。
func (e *Engine) EnsureData(dir string) (site, ip bool) {
	_, err1 := os.Stat(filepath.Join(dir, "geosite.dat"))
	_, err2 := os.Stat(filepath.Join(dir, "geoip.dat"))
	return err1 == nil, err2 == nil
}

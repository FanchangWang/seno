package api

// geo 分类清单与本机网卡清单：Web UI 的 geosite / geoip 下拉、直连网卡下拉
// 都靠这两份数据，避免在页面上手打分类名或网卡名。

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/rule"
)

type geoCatalog struct {
	mu      sync.Mutex
	key     string // 文件 mtime+size 拼出来的缓存键
	geosite []string
	geoip   []string
	siteErr string
	ipErr   string
}

var catalogCache geoCatalog

// handleCatalog 返回 geosite / geoip 分类清单。dat 文件第一次读取后会按
// mtime+size 缓存，之后请求只是拷贝切片。
func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	dir := s.d.DataDir
	if dir == "" {
		dir = "data"
	}
	sitePath := filepath.Join(dir, rule.GeoFileSite)
	ipPath := filepath.Join(dir, rule.GeoFileIP)

	key := fileStamp(sitePath) + "|" + fileStamp(ipPath)
	catalogCache.mu.Lock()
	if catalogCache.key != key {
		catalogCache.key = key
		catalogCache.geosite, catalogCache.siteErr = loadCodes(sitePath, rule.ListGeoSiteCodes)
		catalogCache.geoip, catalogCache.ipErr = loadCodes(ipPath, rule.ListGeoIPCodes)
	}
	// 缺哪个文件就把哪个给空数组：null 会让前端 .length 直接抛错。
	site, ip := catalogCache.geosite, catalogCache.geoip
	if site == nil {
		site = []string{}
	}
	if ip == nil {
		ip = []string{}
	}
	out := map[string]any{
		"geosite": site,
		"geoip":   ip,
	}
	if catalogCache.siteErr != "" {
		out["geosite_error"] = catalogCache.siteErr
	}
	if catalogCache.ipErr != "" {
		out["geoip_error"] = catalogCache.ipErr
	}
	catalogCache.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func loadCodes(path string, fn func(string) ([]string, error)) ([]string, string) {
	list, err := fn(path)
	if err != nil {
		return nil, err.Error()
	}
	return list, ""
}

func fileStamp(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "missing"
	}
	return st.ModTime().Format(time.RFC3339Nano) + ":" + itoa(st.Size())
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// handleNet 返回本机可用于直连出口的网卡名，给 TUN 的"直连网卡"下拉用。
// 容器/网桥类虚拟网卡（veth*、docker0、br-*、virbr* 等）对直连出口没有意义，
// 小主机上这类虚拟网卡能有十几张，混进下拉框只会让人选错，这里一律过滤；
// 已断开的网卡（没有 IPv4）同样过滤，但如果过滤后一张不剩，则退回列出全部
// 非虚拟网卡，免得 IPv6-only 的机器上没法选。
func (s *Server) handleNet(w http.ResponseWriter, r *http.Request) {
	ifaces, err := net.Interfaces()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var all, withIP []string
	for _, in := range ifaces {
		if in.Flags&net.FlagUp == 0 || in.Flags&net.FlagLoopback != 0 || skipIface(in.Name) {
			continue
		}
		all = append(all, in.Name)
		if hasIPv4(&in) {
			withIP = append(withIP, in.Name)
		}
	}
	names := withIP
	if len(names) == 0 {
		names = all
	}
	sort.Strings(names)
	writeJSON(w, http.StatusOK, map[string]any{"interfaces": append([]string{"auto"}, names...)})
}

// skipIface 判断是否为容器、网桥、隧道类虚拟网卡。vEthernet（WSL/Hyper-V）
// 与 VMware 虚拟网卡保留，它们可能是用户真实的出口。
func skipIface(name string) bool {
	for _, p := range []string{"veth", "docker", "br-", "virbr", "cni", "flannel", "kube", "dummy", "zt", "tailscale", "seno"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func hasIPv4(in *net.Interface) bool {
	addrs, err := in.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			return true
		}
	}
	return false
}

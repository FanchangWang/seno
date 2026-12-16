package rule

// 读取 .dat（protobuf）规则集。结构见需求 3.3：
//
//	GeoSiteList { repeated GeoSite entry = 1 }
//	GeoSite     { string country_code = 1; repeated Domain domain = 2 }
//	Domain      { Type type = 1; string value = 2; repeated Attribute attribute = 3 }
//	Attribute   { string key = 1; bool bool_value = 2 }
//	GeoIPList   { repeated GeoIP entry = 1 }
//	GeoIP       { string country_code = 1; repeated CIDR cidr = 2 }
//	CIDR        { bytes ip = 1; uint32 prefix = 2 }
//
// 解析是流式的：只把规则引用到的 country_code 物化，其余字节直接跳过。

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
	"sort"
	"strings"
)

// GeoSiteWant 描述要物化的 geosite 集合：集合名 -> 需要的 attribute（空表示不过滤）。
type GeoSiteWant map[string]string

// GeoIPWant 是需要的 geoip 集合名集合。
type GeoIPWant map[string]bool

// Categories 把 "microsoft@cn" 拆成 ("microsoft", "cn")。
func Categories(name string) (base, attr string) {
	name = strings.TrimSpace(name)
	if i := strings.IndexByte(name, '@'); i >= 0 {
		return name[:i], name[i+1:]
	}
	return name, ""
}

// ParseGeoSite 从 dat 文件里物化需要的集合。
func ParseGeoSite(path string, want GeoSiteWant) (map[string]*DomainSet, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	wantBase := make(map[string]map[string]bool, len(want))
	for name := range want {
		b, a := Categories(name)
		// dat 里的 country_code 统一是大写（CN / GEOLOCATION-!CN），规则里习惯写小写。
		b = strings.ToLower(b)
		if wantBase[b] == nil {
			wantBase[b] = map[string]bool{}
		}
		if a != "" {
			wantBase[b][strings.ToLower(a)] = true
		}
	}
	out := make(map[string]*DomainSet, len(want))
	for name := range want {
		out[name] = &DomainSet{}
	}
	err = walkMessages(raw, 1, func(msg []byte) error {
		code, domainsRaw, err := readGeoSite(msg)
		if err != nil {
			return err
		}
		code = strings.ToLower(code)
		attrs, ok := wantBase[code]
		if !ok {
			return nil
		}
		for _, d := range domainsRaw {
			if len(attrs) > 0 && !d.hasAnyAttr(attrs) {
				continue
			}
			for name := range want {
				b, _ := Categories(name)
				if strings.ToLower(b) != code {
					continue
				}
				switch d.typ {
				case 0: // Plain：关键词
					out[name].keyword = append(out[name].keyword, strings.ToLower(d.value))
				case 2: // Domain：根域名
					out[name].suffix = append(out[name].suffix, reverseHost(NormalizeHost(d.value)))
				case 3: // Full：精确
					out[name].exact = append(out[name].exact, NormalizeHost(d.value))
				default: // Regex(1) 忽略
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, d := range out {
		d.Finalize()
	}
	return out, nil
}

type geositeDomain struct {
	typ   uint64
	value string
	attrs []string
}

func (d geositeDomain) hasAnyAttr(want map[string]bool) bool {
	for _, a := range d.attrs {
		if want[a] {
			return true
		}
	}
	return false
}

// readGeoSite 解析一条 GeoSite；domains 延后解析不到的部分直接跳过。
func readGeoSite(msg []byte) (string, []geositeDomain, error) {
	var code string
	var domains []geositeDomain
	err := walkFields(msg, func(num int, wire int, v uint64, b []byte) error {
		switch {
		case num == 1 && wire == 2:
			code = string(b)
		case num == 2 && wire == 2:
			d, err := readDomain(b)
			if err != nil {
				return err
			}
			domains = append(domains, d)
		}
		return nil
	})
	return code, domains, err
}

func readDomain(msg []byte) (geositeDomain, error) {
	var d geositeDomain
	err := walkFields(msg, func(num int, wire int, v uint64, b []byte) error {
		switch {
		case num == 1 && wire == 0:
			d.typ = v
		case num == 2 && wire == 2:
			d.value = string(b)
		case num == 3 && wire == 2:
			key := ""
			_ = walkFields(b, func(n2 int, w2 int, v2 uint64, b2 []byte) error {
				if n2 == 1 && w2 == 2 {
					key = string(b2)
				}
				return nil
			})
			if key != "" {
				d.attrs = append(d.attrs, key)
			}
		}
		return nil
	})
	return d, err
}

// ParseGeoIP 从 dat 文件里物化需要的集合。
func ParseGeoIP(path string, want GeoIPWant) (map[string]*IPList, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*IPList, len(want))
	for name := range want {
		out[name] = &IPList{}
	}
	err = walkMessages(raw, 1, func(msg []byte) error {
		var code string
		var cidrs [][2]any
		err := walkFields(msg, func(num int, wire int, v uint64, b []byte) error {
			switch {
			case num == 1 && wire == 2:
				code = string(b)
			case num == 2 && wire == 2:
				var ip []byte
				var bits uint64
				if err := walkFields(b, func(n2 int, w2 int, v2 uint64, b2 []byte) error {
					switch {
					case n2 == 1 && w2 == 2:
						ip = b2
					case n2 == 2 && w2 == 0:
						bits = v2
					}
					return nil
				}); err != nil {
					return err
				}
				cidrs = append(cidrs, [2]any{ip, bits})
			}
			return nil
		})
		if err != nil {
			return err
		}
		code = strings.ToLower(code)
		list, ok := out[code]
		if !ok {
			return nil
		}
		for _, c := range cidrs {
			ip, _ := c[0].([]byte)
			bits := int(c[1].(uint64))
			addr, ok := netip.AddrFromSlice(ip)
			if !ok {
				continue
			}
			if addr.Is4In6() {
				addr = addr.Unmap()
			}
			p, err := addr.Prefix(bits)
			if err == nil {
				list.AddPrefix(p)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, l := range out {
		l.Finalize()
	}
	return out, nil
}

// ListGeoSiteCodes 返回 geosite.dat 里出现的全部分类名（小写）。
// 带 attribute 的集合会额外给出 "code@attr" 形式——规则里就是这么引用的，
// Web UI 的下拉直接拿这份清单，避免用户手打分类名。
func ListGeoSiteCodes(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	err = walkMessages(raw, 1, func(msg []byte) error {
		var code string
		var attrs []string
		if err := walkFields(msg, func(num, wire int, v uint64, b []byte) error {
			switch {
			case num == 1 && wire == 2:
				code = string(b)
			case num == 2 && wire == 2:
				// 只取 domain 里出现的 attribute，域名本身不需要。
				_ = walkFields(b, func(n2, w2 int, v2 uint64, b2 []byte) error {
					if n2 == 3 && w2 == 2 {
						key := ""
						_ = walkFields(b2, func(n3, w3 int, v3 uint64, b3 []byte) error {
							if n3 == 1 && w3 == 2 {
								key = string(b3)
							}
							return nil
						})
						if key != "" {
							attrs = append(attrs, strings.ToLower(key))
						}
					}
					return nil
				})
			}
			return nil
		}); err != nil {
			return err
		}
		code = strings.ToLower(strings.TrimSpace(code))
		if code == "" {
			return nil
		}
		set[code] = true
		for _, a := range attrs {
			set[code+"@"+a] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sortedKeys(set), nil
}

// ListGeoIPCodes 返回 geoip.dat 里出现的全部分类名（小写）。
func ListGeoIPCodes(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	err = walkMessages(raw, 1, func(msg []byte) error {
		return walkFields(msg, func(num, wire int, v uint64, b []byte) error {
			if num == 1 && wire == 2 {
				if code := strings.ToLower(strings.TrimSpace(string(b))); code != "" {
					set[code] = true
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return sortedKeys(set), nil
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// walkMessages 遍历顶层 repeated message 字段（fieldNum）。
func walkMessages(buf []byte, fieldNum int, fn func(msg []byte) error) error {
	return walkFields(buf, func(num int, wire int, v uint64, b []byte) error {
		if num == fieldNum && wire == 2 {
			return fn(b)
		}
		return nil
	})
}

// walkFields 是极简 protobuf 字段遍历：callbacks 收到字段号、wire type、varint 值与 length-delimited 字节。
func walkFields(buf []byte, fn func(num, wire int, v uint64, b []byte) error) error {
	i := 0
	for i < len(buf) {
		tag, n := binary.Uvarint(buf[i:])
		if n <= 0 {
			return fmt.Errorf("protobuf: 非法 tag")
		}
		i += n
		num := int(tag >> 3)
		wire := int(tag & 7)
		switch wire {
		case 0:
			v, n := binary.Uvarint(buf[i:])
			if n <= 0 {
				return fmt.Errorf("protobuf: 非法 varint")
			}
			i += n
			if err := fn(num, wire, v, nil); err != nil {
				return err
			}
		case 1:
			if i+8 > len(buf) {
				return fmt.Errorf("protobuf: 截断 fixed64")
			}
			if err := fn(num, wire, binary.LittleEndian.Uint64(buf[i:]), nil); err != nil {
				return err
			}
			i += 8
		case 2:
			l, n := binary.Uvarint(buf[i:])
			if n <= 0 || i+n+int(l) > len(buf) {
				return fmt.Errorf("protobuf: 截断 length-delimited")
			}
			i += n
			if err := fn(num, wire, 0, buf[i:i+int(l)]); err != nil {
				return err
			}
			i += int(l)
		case 5:
			if i+4 > len(buf) {
				return fmt.Errorf("protobuf: 截断 fixed32")
			}
			if err := fn(num, wire, uint64(binary.LittleEndian.Uint32(buf[i:])), nil); err != nil {
				return err
			}
			i += 4
		default:
			return fmt.Errorf("protobuf: 不支持 wire type %d", wire)
		}
	}
	return nil
}

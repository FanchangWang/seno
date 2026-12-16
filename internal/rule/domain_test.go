package rule

import "testing"

func TestDomainSetSyntax(t *testing.T) {
	d := &DomainSet{}
	for _, p := range []string{
		"example.com", "+.plus.com", ".sub-only.com", "*.one-level.com",
		"full:exact.com", "keyword:track", "*",
	} {
		if !d.Add(p) {
			t.Fatalf("Add(%q) 失败", p)
		}
	}
	d.Finalize()

	cases := []struct {
		host string
		want bool
	}{
		{"example.com", true},
		{"a.example.com", true},
		{"a.b.example.com", true},
		{"notexample.com", false},
		{"plus.com", true},
		{"x.plus.com", true},
		{"sub-only.com", false},
		{"x.sub-only.com", true},
		{"x.y.sub-only.com", true},
		{"one-level.com", false},
		{"a.one-level.com", true},
		{"a.b.one-level.com", false},
		{"exact.com", true},
		{"www.exact.com", false},
		{"mytracker.net", true},
		{"localhost", true},
		{"localhost.localdomain", false}, // "*" 只覆盖无点主机名
		{"baidu.com", false},
	}
	for _, c := range cases {
		if got := d.Match(c.host); got != c.want {
			t.Errorf("Match(%q)=%v, want %v", c.host, got, c.want)
		}
	}
}

// TestDomainSetSuffixNotAdjacent 回归测试：反向排序后，目标域名的各级后缀
// 不一定是二分位置的相邻项，中间可能夹着同前缀的更长的域名。
func TestDomainSetSuffixNotAdjacent(t *testing.T) {
	d := &DomainSet{}
	for _, p := range []string{"baidu.com", "baidu.trip"} {
		if !d.Add(p) {
			t.Fatalf("Add(%q) 失败", p)
		}
	}
	d.Finalize()
	for _, h := range []string{"www.baidu.com", "a.b.baidu.com", "m.baidu.com"} {
		if !d.Match(h) {
			t.Errorf("Match(%q) 应为 true（.com 后缀被 .trip 条目夹在中间）", h)
		}
	}
	if d.Match("www.baidu.travel") {
		t.Error("Match(www.baidu.travel) 应为 false")
	}
}

func TestDomainSetDuplicate(t *testing.T) {
	d := &DomainSet{}
	if !d.Add("a.com") {
		t.Fatal("首次添加应成功")
	}
	if d.Add("a.com") {
		t.Fatal("重复添加应返回 false")
	}
	if d.Add("A.COM.") {
		t.Fatal("大小写与末尾点归一后应视为重复")
	}
}

func TestIPList(t *testing.T) {
	l := &IPList{}
	for _, c := range []string{"10.0.0.0/8", "192.168.1.0/24", "2001:db8::/32"} {
		if !l.AddCIDR(c) {
			t.Fatalf("AddCIDR(%q) 失败", c)
		}
	}
	l.Finalize()
	cases := []struct {
		ip   string
		want bool
	}{
		{"10.1.2.3", true},
		{"11.0.0.1", false},
		{"192.168.1.200", true},
		{"192.168.2.1", false},
		{"2001:db8::1", true},
		{"2001:db9::1", false},
	}
	for _, c := range cases {
		a := mustAddr(t, c.ip)
		if got := l.Match(a); got != c.want {
			t.Errorf("Match(%s)=%v, want %v", c.ip, got, c.want)
		}
	}
}

func TestStatusSpec(t *testing.T) {
	cases := []struct {
		raw   string
		codes []int
		any   bool
	}{
		{"2xx", nil, true},
		{"204", []int{204}, false},
		{"[200, 204]", []int{200, 204}, false},
	}
	for _, c := range cases {
		var s StatusSpec
		if err := s.UnmarshalYAML(scalarOrSeq(t, c.raw)); err != nil {
			t.Fatalf("%s: %v", c.raw, err)
		}
		if s.Any2xx != c.any {
			t.Errorf("%s: Any2xx=%v, want %v", c.raw, s.Any2xx, c.any)
		}
		if len(s.Codes) != len(c.codes) {
			t.Errorf("%s: codes=%v, want %v", c.raw, s.Codes, c.codes)
		}
	}
}

func TestPrivateSets(t *testing.T) {
	d := privateDomains()
	for _, h := range []string{"localhost", "nas.local", "router.lan", "x.home.arpa"} {
		if !d.Match(h) {
			t.Errorf("%s 应属于 private", h)
		}
	}
	if d.Match("example.com") {
		t.Error("example.com 不应属于 private")
	}
	ips := privateIPs()
	for _, s := range []string{"127.0.0.1", "192.168.1.1", "10.1.1.1", "172.20.0.1", "::1", "fd00::1"} {
		if !ips.Match(mustAddr(t, s)) {
			t.Errorf("%s 应属于 private", s)
		}
	}
	if ips.Match(mustAddr(t, "1.1.1.1")) {
		t.Error("1.1.1.1 不应属于 private")
	}
}

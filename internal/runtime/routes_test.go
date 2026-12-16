package runtime

import (
	"fmt"
	"testing"
)

func TestRouteLogListNewestFirst(t *testing.T) {
	l := newRouteLog()
	l.add(RouteHit{Host: "chatgpt.com", Node: "node-a", OK: true})
	l.add(RouteHit{Host: "baidu.com", Node: "direct", OK: true})
	l.add(RouteHit{Host: "chatgpt.com", Node: "node-b", OK: true})

	all := l.list("", 10)
	if len(all) != 3 {
		t.Fatalf("期望 3 条，得到 %d", len(all))
	}
	if all[0].Node != "node-b" || all[2].Node != "node-a" {
		t.Fatalf("顺序应为最新在前，得到 %v", all)
	}

	only := l.list("ChatGPT.com", 10)
	if len(only) != 2 {
		t.Fatalf("按域名过滤期望 2 条，得到 %d", len(only))
	}
	if only[0].Node != "node-b" || only[1].Node != "node-a" {
		t.Fatalf("过滤结果顺序异常: %v", only)
	}
}

func TestRouteLogChanged(t *testing.T) {
	l := newRouteLog()
	if !l.add(RouteHit{Host: "a.com", Node: "n1", OK: true}) {
		t.Fatalf("首次命中应视为变化")
	}
	if l.add(RouteHit{Host: "a.com", Node: "n1", OK: true}) {
		t.Fatalf("同一节点重复命中不应视为变化")
	}
	if !l.add(RouteHit{Host: "a.com", Node: "n2", OK: true}) {
		t.Fatalf("节点变化应视为变化")
	}
	if !l.add(RouteHit{Host: "a.com", Err: "NO_CANDIDATE"}) {
		t.Fatalf("从成功变失败应视为变化")
	}
	if l.add(RouteHit{Host: "a.com", Err: "NO_CANDIDATE"}) {
		t.Fatalf("同一失败原因重复不应视为变化")
	}
}

func TestRouteLogRingWrap(t *testing.T) {
	l := newRouteLog()
	for i := 0; i < routeRingSize+10; i++ {
		l.add(RouteHit{Host: fmt.Sprintf("h%d.com", i), Node: "n", OK: true})
	}
	got := l.list("", routeRingSize)
	if len(got) != routeRingSize {
		t.Fatalf("环形容量应为 %d，得到 %d", routeRingSize, len(got))
	}
	if got[0].Host != fmt.Sprintf("h%d.com", routeRingSize+9) {
		t.Fatalf("最新一条应为最后写入，得到 %q", got[0].Host)
	}
	if got[len(got)-1].Host != "h10.com" {
		t.Fatalf("最旧一条应为 h10.com，得到 %q", got[len(got)-1].Host)
	}
}

func TestRouteLogLimit(t *testing.T) {
	l := newRouteLog()
	for i := 0; i < 5; i++ {
		l.add(RouteHit{Host: "a.com", Node: "n", OK: true})
	}
	if got := l.list("", 2); len(got) != 2 {
		t.Fatalf("limit=2 应返回 2 条，得到 %d", len(got))
	}
	if got := l.list("", 0); len(got) != 5 {
		t.Fatalf("limit=0 应使用默认值，得到 %d 条", len(got))
	}
}

func TestNormalizeRouteHost(t *testing.T) {
	cases := map[string]string{
		"ChatGPT.com.": "chatgpt.com",
		"  a.com  ":    "a.com",
		"":             "-",
	}
	for in, want := range cases {
		if got := normalizeRouteHost(in); got != want {
			t.Fatalf("normalizeRouteHost(%q)=%q，期望 %q", in, got, want)
		}
	}
}

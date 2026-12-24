// Package version 是版本号的唯一来源。
//
// 以前版本号散在各处：导入节点写 seno/0.4、geo 下载写 seno/0.5、探测写 seno-probe/1，
// 发版时没有任何一处能代表"这是哪个版本"。现在全部从这里取。
package version

// Version 是当前发布版本。发布构建用
//
//	-ldflags "-X github.com/FanchangWang/seno/internal/version.Version=v0.3.0"
//
// 覆盖；不传时就是仓库里的这个值，所以从源码直接编译也不会显示 develop。
var Version = "v0.3.0"

// UA 是普通 HTTP 客户端（订阅拉取、节点导入、geo 下载）的 User-Agent。
func UA() string { return "seno/" + Version }

// ProbeUA 是探测请求的 User-Agent。单独一个前缀，是为了在看节点侧日志时
// 能一眼分清"这是 seno 在测速"还是"这是用户在访问"。
func ProbeUA() string { return "seno-probe/" + Version }

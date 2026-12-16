// 配置落地适配：把"这份配置搬到这台机器上未必成立"的项在启动前处理掉。
//
// 配置文件是会在机器之间搬的（导出/导入、直接拷 config 目录、从 Linux 搬到
// Windows 试）。其中 TUN 跟平台和构建方式都有关：配置开关照写、照保留，
// 当前机器做不到就按关闭启动并给一条横幅，原因由 tun.Reason 给出一句话。
//
// 端口不做兜底：配置里写的是哪个端口就用哪个，绑不上就启动失败、把原因报出来。
// 偷偷换端口会让"我在用的地址"和配置对不上，比直接报错难查得多。
package app

import (
	"log/slog"
	"net"
	"sync"

	senotun "github.com/FanchangWang/seno/internal/tun"

	"github.com/FanchangWang/seno/internal/config"
)

// hostNote 是一条"启动时被适配过"的记录，前端当横幅显示。
type hostNote struct {
	Level  string
	Title  string
	Detail string
}

var hostNotes struct {
	mu    sync.Mutex
	items []hostNote
}

func noteHost(n hostNote) {
	hostNotes.mu.Lock()
	hostNotes.items = append(hostNotes.items, n)
	hostNotes.mu.Unlock()
}

func hostNoteList() []hostNote {
	hostNotes.mu.Lock()
	defer hostNotes.mu.Unlock()
	out := make([]hostNote, len(hostNotes.items))
	copy(out, hostNotes.items)
	return out
}

func resetHostNotes() {
	hostNotes.mu.Lock()
	hostNotes.items = nil
	hostNotes.mu.Unlock()
}

// adaptToHost 就地修正配置里"这台机器做不到"的项。
// 目前只有 TUN：平台层说做不到，就按关闭启动，配置里的开关原样保留。
func adaptToHost(cfg *config.Config, log *slog.Logger) {
	if cfg.TUN.Enabled {
		if reason := senotun.Reason(); reason != "" {
			cfg.TUN.Enabled = false
			log.Warn("TUN 用不了，已按关闭启动", "reason", reason)
			noteHost(hostNote{
				Level:  "warn",
				Title:  "TUN 没能启动，已按关闭继续运行",
				Detail: reason + "。配置里的开关保留不动；整机流量请先走混合端口。",
			})
		}
	}
}

// tryListen 试绑一下地址，能绑就立刻释放（只做可用性判断）。
func tryListen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return ln.Close()
}

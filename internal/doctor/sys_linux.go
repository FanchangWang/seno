//go:build linux

package doctor

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// diskFree 返回数据目录所在文件系统的可用字节与总量。
func diskFree(dir string) (free, total int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	// Bsize 在部分 32 位平台是 int32，统一转 int64 再乘，避免溢出。
	bs := int64(st.Bsize)
	return int64(st.Bavail) * bs, int64(st.Blocks) * bs, nil
}

// memAvailable 读 /proc/meminfo 的 MemAvailable 与 MemTotal。
// 用 MemAvailable 而不是 MemFree：后者不含可回收的 cache，会把正常机器报成内存不足。
func memAvailable() (avail, total int64, err error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "MemAvailable:"):
			avail = meminfoKB(line)
		case strings.HasPrefix(line, "MemTotal:"):
			total = meminfoKB(line)
		}
	}
	if avail == 0 || total == 0 {
		return 0, 0, fmt.Errorf("meminfo 缺字段")
	}
	return avail * 1024, total * 1024, nil
}

func meminfoKB(line string) int64 {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	n, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func tunDevice() (string, error) {
	const dev = "/dev/net/tun"
	if _, err := os.Stat(dev); err != nil {
		return "", fmt.Errorf("%s 不存在", dev)
	}
	return dev, nil
}

//go:build windows

package doctor

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// diskFree 取数据目录所在盘的可用与总字节。
func diskFree(dir string) (free, total int64, err error) {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	proc := kernel32.NewProc("GetDiskFreeSpaceExW")
	if proc.Find() != nil {
		return 0, 0, fmt.Errorf("GetDiskFreeSpaceExW 不可用")
	}
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, err
	}
	var freeBytes, totalBytes, totalFree uint64
	r, _, e := proc.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeBytes)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r == 0 {
		return 0, 0, e
	}
	return int64(freeBytes), int64(totalBytes), nil
}

// memAvailable 用 GlobalMemoryStatusEx 取物理内存与可用量。
func memAvailable() (avail, total int64, err error) {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	proc := kernel32.NewProc("GlobalMemoryStatusEx")
	if proc.Find() != nil {
		return 0, 0, fmt.Errorf("GlobalMemoryStatusEx 不可用")
	}
	var st struct {
		Length               uint32
		MemoryLoad           uint32
		TotalPhys            uint64
		AvailPhys            uint64
		TotalPageFile        uint64
		AvailPageFile        uint64
		TotalVirtual         uint64
		AvailVirtual         uint64
		AvailExtendedVirtual uint64
	}
	st.Length = uint32(unsafe.Sizeof(st))
	r, _, e := proc.Call(uintptr(unsafe.Pointer(&st)))
	if r == 0 {
		return 0, 0, e
	}
	return int64(st.AvailPhys), int64(st.TotalPhys), nil
}

// tunDevice 在 Windows 上判断 TUN 能不能起：wintun 的 DLL 已编进二进制，
// 真正的门槛是管理员权限（创建适配器、改路由、改 DNS 都要）。
func tunDevice() (string, error) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return "", fmt.Errorf("需要管理员权限（请以管理员身份运行 seno）")
	}
	return "wintun（管理员权限已具备）", nil
}

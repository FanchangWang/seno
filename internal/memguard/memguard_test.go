package memguard

import (
	"context"
	"testing"
	"time"
)

func TestRSSMBReadsRealValue(t *testing.T) {
	mb, ok := RSSMB()
	if !ok {
		t.Fatal("无法读取进程内存占用")
	}
	if mb <= 0 || mb > 100000 {
		t.Fatalf("RSS 数值不合理: %d MB", mb)
	}
}

// 硬阈值到点必须触发回调，否则"整机被拖死"的兜底就不存在。
func TestWatchFiresHardOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hit := make(chan int64, 2)
	go Watch(ctx, Options{
		HardMB:   1, // 任何进程都超过 1MB
		Interval: 5 * time.Millisecond,
		OnHard: func(mb int64) {
			hit <- mb
			cancel()
		},
	})
	select {
	case <-hit:
	case <-time.After(3 * time.Second):
		t.Fatal("硬阈值未触发")
	}
}

// 软阈值只在越界瞬间触发一次，不能每个 tick 都回调，否则会反复暂停探测。
func TestWatchSoftFiresOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := make(chan struct{}, 4)
	go Watch(ctx, Options{
		SoftMB:   1,
		Interval: 5 * time.Millisecond,
		OnSoft:   func(int64) { calls <- struct{}{} },
	})
	time.Sleep(120 * time.Millisecond)
	cancel()
	if n := len(calls); n != 1 {
		t.Fatalf("软阈值触发次数应为 1，实际 %d", n)
	}
}

// 两档都不配置时不应介入：直接返回，不占 goroutine。
func TestWatchDisabledReturns(t *testing.T) {
	done := make(chan struct{})
	go func() {
		Watch(context.Background(), Options{Interval: time.Millisecond})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("阈值全为 0 时应立即返回")
	}
}

package stallhttp

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCountingReaderCountsOnlyRealBytes(t *testing.T) {
	var counter atomic.Int64
	reader := &CountingReader{Reader: strings.NewReader("hello"), Counter: &counter}
	buffer := make([]byte, 2)
	total := 0
	for {
		read, err := reader.Read(buffer)
		total += read
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if total != 5 || counter.Load() != 5 {
		t.Fatalf("read %d bytes, counter = %d", total, counter.Load())
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestCountingReaderPassesErrorsThrough(t *testing.T) {
	var counter atomic.Int64
	reader := &CountingReader{Reader: failingReader{}, Counter: &counter}
	if _, err := reader.Read(make([]byte, 4)); err == nil {
		t.Fatal("read error must propagate")
	}
	if counter.Load() != 0 {
		t.Fatalf("no bytes may be counted on error, got %d", counter.Load())
	}
}

// 零进展（含"连接建立后一直没有首字节"）：超过 stall 就 cancel，中断在途读取。
func TestWatchdogCancelsStalledTransfer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var counter atomic.Int64
	stop := StartWatchdog(ctx, cancel, &counter, 60*time.Millisecond, 10*time.Millisecond)
	defer stop()

	select {
	case <-ctx.Done():
	case <-time.After(600 * time.Millisecond):
		t.Fatal("watchdog did not cancel a transfer with zero progress")
	}
}

// 有进展：字节持续增长时不能误杀（校园网慢速但正常的下载）。
func TestWatchdogKeepsRunningWhileBytesArrive(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var counter atomic.Int64
	stop := StartWatchdog(ctx, cancel, &counter, 80*time.Millisecond, 10*time.Millisecond)
	defer stop()

	deadline := time.Now().Add(240 * time.Millisecond)
	for time.Now().Before(deadline) {
		counter.Add(1024)
		time.Sleep(10 * time.Millisecond)
		if ctx.Err() != nil {
			t.Fatal("watchdog cancelled a transfer that was making progress")
		}
	}
}

// 停止函数必须幂等：下载成功/失败两条路径都会调用，重复调用不能 panic。
func TestWatchdogStopIsIdempotent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var counter atomic.Int64
	stop := StartWatchdog(ctx, cancel, &counter, time.Second, 5*time.Millisecond)
	stop()
	stop()
}

// 外部先取消 ctx：watchdog 退出，stop 仍可安全调用。
func TestWatchdogExitsOnContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var counter atomic.Int64
	stop := StartWatchdog(ctx, cancel, &counter, time.Second, 5*time.Millisecond)
	cancel()
	time.Sleep(20 * time.Millisecond)
	stop()
}

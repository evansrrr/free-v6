package backgroundjob

import (
	"sync"
	"testing"
)

func TestJobLifecycle(t *testing.T) {
	var job Job
	if snap := job.Snapshot(); snap.State != "idle" || snap.Busy {
		t.Fatalf("zero value must be idle, got %+v", snap)
	}
	if !job.Begin() {
		t.Fatal("an idle job must start")
	}
	if job.Begin() {
		t.Fatal("a running job must reject re-entry (the caller answers 409)")
	}
	job.SetProgress(10, -1) // Content-Length 未知
	if snap := job.Snapshot(); snap.State != "downloading" || snap.Done != 10 || snap.Total != -1 {
		t.Fatalf("progress not reflected: %+v", snap)
	}
	job.SetTotal(100)
	if snap := job.Snapshot(); snap.Total != 100 || snap.Done != 10 {
		t.Fatalf("SetTotal must not reset the counter: %+v", snap)
	}

	job.Finish("done", "")
	snap := job.Snapshot()
	if snap.State != "done" || snap.Busy || snap.Err != "" {
		t.Fatalf("after done: %+v", snap)
	}

	// 结束后可以再开一轮，且计数器清零。
	if !job.Begin() {
		t.Fatal("a finished job must start again")
	}
	if snap := job.Snapshot(); snap.Done != 0 || snap.Total != -1 {
		t.Fatalf("Begin must reset the counters: %+v", snap)
	}
	job.Finish("error", "下载失败：镜像不可用")
	if snap := job.Snapshot(); snap.State != "error" || snap.Err == "" || snap.Busy {
		t.Fatalf("after error: %+v", snap)
	}
}

// 进度由下载 goroutine 高频写、由轮询端点并发读：两边都不该阻塞对方。
func TestJobConcurrentProgressAndSnapshot(t *testing.T) {
	var job Job
	job.Begin()

	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				job.SetProgress(int64(i), 500)
			}
		}()
	}
	for reader := 0; reader < 2; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				snap := job.Snapshot()
				if snap.State != "downloading" {
					t.Errorf("state changed mid-download: %q", snap.State)
					return
				}
				_ = job.StallCounter().Load()
			}
		}()
	}
	wg.Wait()

	job.Finish("done", "")
	if snap := job.Snapshot(); snap.State != "done" || snap.Done != 499 {
		t.Fatalf("final state: %+v", snap)
	}
}

func TestJobWithLockGuardsPayload(t *testing.T) {
	var job Job
	version := ""
	job.WithLock(func() { version = "core-v0.3.0" })
	if version != "core-v0.3.0" {
		t.Fatalf("WithLock did not run fn: %q", version)
	}
}

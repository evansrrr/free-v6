//go:build windows

package mihomo

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// R4-4(d)：WithSessionLock 的 WAIT_TIMEOUT 分支——锁被别人持有、预算耗尽时
// 必须返回可读错误，而不是把调用方放进临界区，也不是无限等待。
//
// 持有者挂死是唯一真实的 WAIT_TIMEOUT 来源：测试在一条锁定的 OS 线程上
// 占住同名互斥量不释放，把预算压短后断言超时错误。互斥量的重入按线程计，
// 持有者线程必须 LockOSThread，否则 WithSessionLock 可能恰好落在同一线程
// 上"免费"拿到锁（这正是 WithSessionLock 注释里警告的自死锁形状）。
func TestWithSessionLockTimesOutWhenHeld(t *testing.T) {
	acquired := make(chan struct{})
	release := make(chan struct{})
	holderFailed := false
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		name, err := windows.UTF16PtrFromString(sessionLockName)
		if err != nil {
			t.Error(err)
			holderFailed = true
			close(acquired)
			return
		}
		handle, err := windows.CreateMutex(nil, false, name)
		if err != nil {
			t.Error(err)
			holderFailed = true
			close(acquired)
			return
		}
		defer windows.CloseHandle(handle)
		event, waitErr := windows.WaitForSingleObject(handle, 0)
		if waitErr != nil || (event != windows.WAIT_OBJECT_0 && event != windows.WAIT_ABANDONED) {
			t.Errorf("precondition: could not hold the session lock (event=%v err=%v)", event, waitErr)
			holderFailed = true
			close(acquired)
			return
		}
		defer windows.ReleaseMutex(handle)
		close(acquired)
		<-release
	}()
	<-acquired

	original := sessionLockTimeout
	sessionLockTimeout = 300 * time.Millisecond
	t.Cleanup(func() {
		sessionLockTimeout = original
		close(release)
	})
	if holderFailed {
		t.Skip("holder goroutine could not take the lock; timing makes this unusable")
	}

	err := WithSessionLock(func() error { return nil })
	if err == nil {
		t.Fatal("the busy lock must be reported, never entered")
	}
	if !strings.Contains(err.Error(), "session lock busy") {
		t.Fatalf("error should explain the wait budget: %v", err)
	}
}

// R4-4(d) 续：锁空闲时正常进入临界区并执行 fn（守卫不把快路径也拦掉）。
func TestWithSessionLockRunsWhenFree(t *testing.T) {
	original := sessionLockTimeout
	sessionLockTimeout = 2 * time.Second
	t.Cleanup(func() { sessionLockTimeout = original })

	ran := false
	if err := WithSessionLock(func() error { ran = true; return nil }); err != nil {
		t.Fatalf("free lock must run fn: %v", err)
	}
	if !ran {
		t.Fatal("fn did not run")
	}
}

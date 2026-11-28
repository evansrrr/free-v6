// Package backgroundjob 是"POST 触发 + 前端轮询进度"两台后台下载状态机
// （内核下载 / 应用更新）共用的骨架（R4-3）。
//
// 骨架负责：busy 防重入、idle|downloading|done|error 四态迁移、字节进度
// 计数器（total=-1 表示 Content-Length 未知）、错误文本。调用方通过
// WithLock 保护自有载荷字段（版本/路径/哈希），并保证各自轮询端点的
// JSON 字段不变。
//
// 并发模型与原实现一致：Begin/Finish/Snapshot 走同一把锁；done/total 是
// 原子计数器，下载 goroutine 内随数据流高频 Store，轮询端点原子 Load。
package backgroundjob

import (
	"sync"
	"sync/atomic"
)

// Job 是一台后台下载状态机。零值即 idle。
type Job struct {
	mu    sync.Mutex
	state string // idle | downloading | done | error
	busy  bool
	err   string
	done  atomic.Int64
	total atomic.Int64 // -1 while Content-Length is unknown
}

// Begin 空闲→下载中。已在进行时返回 false（调用方回 409）；成功则清零
// 计数器与错误并进入 downloading。
func (j *Job) Begin() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.busy {
		return false
	}
	j.busy = true
	j.state = "downloading"
	j.err = ""
	j.done.Store(0)
	j.total.Store(-1)
	return true
}

// Finish 落终态（"done" 或 "error"）并释放 busy。
func (j *Job) Finish(state, errText string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.state = state
	j.err = errText
	j.busy = false
}

// SetProgress 上报字节进度（下载 goroutine 内随数据流触发，必须廉价）。
func (j *Job) SetProgress(received, total int64) {
	j.done.Store(received)
	j.total.Store(total)
}

// SetTotal 只改 total：下载器拿到 Content-Length 后单独写（done 仍在计数）。
func (j *Job) SetTotal(total int64) {
	j.total.Store(total)
}

// StallCounter 暴露 received 字节计数器：stallhttp watchdog 与下载器的
// MultiWriter 计数器都需要 *atomic.Int64，它们与 SetProgress 写的是同一个值。
func (j *Job) StallCounter() *atomic.Int64 {
	return &j.done
}

// Snapshot 是轮询端点用的状态快照。
type Snapshot struct {
	State string
	Err   string
	Busy  bool
	Done  int64
	Total int64
}

// Snapshot 读取当前状态（计数器走原子读，不与锁交互）。零值状态归一为
// idle（状态机的 var 初始化器已随重构取消）。
func (j *Job) Snapshot() Snapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	state := j.state
	if state == "" {
		state = "idle"
	}
	return Snapshot{
		State: state,
		Err:   j.err,
		Busy:  j.busy,
		Done:  j.done.Load(),
		Total: j.total.Load(),
	}
}

// WithLock 供调用方在同一把锁内保护自有载荷字段；fn 必须短小（轮询端点
// 也要拿这把锁）。
func (j *Job) WithLock(fn func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	fn()
}

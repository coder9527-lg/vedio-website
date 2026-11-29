// Package jobstatus 提供后台周期性/常驻任务的内存运行状态注册表。
// 状态仅保留"最近一次"运行信息，纯内存、不落库、进程重启即归零，
// 契合本项目零数据库基线与低配 NAS 的资源约束。
package jobstatus

import (
	"encoding/json"
	"sync"
	"time"
)

// 后台任务的稳定标识 key，供各任务埋点与页面展示统一引用。
const (
	KeyRescan        = "rescan"         // 定时全量兜底扫描
	KeyShareCleanup  = "share_cleanup"  // 过期分享定时清理
	KeyWatcher       = "watcher"        // 文件监听（fsnotify 事件驱动）
	KeyTranscodeReap = "transcode_reap" // 转码会话空闲回收
)

// Status 描述单个后台任务的静态调度信息与最近一次运行状态。
type Status struct {
	Key         string        `json:"key"`
	Name        string        `json:"name"`
	Enabled     bool          `json:"enabled"`
	EventDriven bool          `json:"eventDriven"` // 事件驱动（无固定 tick），如下次运行时间不适用
	Interval    time.Duration `json:"interval"`    // 调度周期；事件驱动时为防抖窗口
	LastRun     time.Time     `json:"lastRun"`     // 零值表示尚未运行
	NextRun     time.Time     `json:"nextRun"`     // 零值表示不适用（事件驱动/已停用/尚未运行）
	LastResult  string        `json:"lastResult"`  // 最近一次成功的结果摘要
	LastError   string        `json:"lastError"`   // 最近一次失败的错误信息，空表示无失败
	RunCount    int64         `json:"runCount"`
}

// jsonStatus 是 Status 的序列化镜像：零值时间（尚未运行/不适用）输出 null，
// 避免接口直接吐出 Go 零值 "0001-01-01T00:00:00Z" 误导脚本化巡检。
type jsonStatus struct {
	Key         string        `json:"key"`
	Name        string        `json:"name"`
	Enabled     bool          `json:"enabled"`
	EventDriven bool          `json:"eventDriven"`
	Interval    time.Duration `json:"interval"`
	LastRun     *time.Time    `json:"lastRun"`
	NextRun     *time.Time    `json:"nextRun"`
	LastResult  string        `json:"lastResult"`
	LastError   string        `json:"lastError"`
	RunCount    int64         `json:"runCount"`
}

// MarshalJSON 把零值运行时间编码为 null，非零值保留 RFC3339 时间戳。
func (s Status) MarshalJSON() ([]byte, error) {
	out := jsonStatus{
		Key:         s.Key,
		Name:        s.Name,
		Enabled:     s.Enabled,
		EventDriven: s.EventDriven,
		Interval:    s.Interval,
		LastResult:  s.LastResult,
		LastError:   s.LastError,
		RunCount:    s.RunCount,
	}
	if !s.LastRun.IsZero() {
		out.LastRun = &s.LastRun
	}
	if !s.NextRun.IsZero() {
		out.NextRun = &s.NextRun
	}
	return json.Marshal(out)
}

// Registry 是线程安全的任务状态注册表，按首次注册顺序维护任务。
type Registry struct {
	mu    sync.RWMutex
	jobs  map[string]*Status
	order []string
}

// New 创建空注册表。
func New() *Registry {
	return &Registry{jobs: make(map[string]*Status)}
}

// Register 登记任务的静态信息（名称/启用/周期/事件驱动）。
// 重复注册同一 key 时仅更新静态信息，保留已累计的运行统计；首次注册记录展示顺序。
func (r *Registry) Register(key string, st Status) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.jobs[key]; ok {
		existing.Name = st.Name
		existing.Enabled = st.Enabled
		existing.EventDriven = st.EventDriven
		existing.Interval = st.Interval
		return
	}
	st.Key = key
	r.jobs[key] = &st
	r.order = append(r.order, key)
}

// RecordSuccess 记录一次成功运行：刷新上次/下次运行时间、结果摘要并清空错误，累计运行次数。
func (r *Registry) RecordSuccess(key, result string) {
	r.record(key, result, false)
}

// RecordFailure 记录一次失败运行：刷新时间与错误信息，保留上次成功的结果摘要。
func (r *Registry) RecordFailure(key, errMsg string) {
	r.record(key, errMsg, true)
}

// record 是成功/失败共用的状态更新逻辑，持写锁；未注册的 key 与 nil 接收者均安全跳过。
func (r *Registry) record(key, message string, failed bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[key]
	if !ok {
		return
	}
	now := time.Now()
	j.LastRun = now
	// 仅固定周期任务推算下次运行；事件驱动或无周期任务留零值，避免伪造时间。
	if !j.EventDriven && j.Interval > 0 {
		j.NextRun = now.Add(j.Interval)
	} else {
		j.NextRun = time.Time{}
	}
	if failed {
		j.LastError = message
	} else {
		j.LastResult = message
		j.LastError = ""
	}
	j.RunCount++
}

// Snapshot 按注册顺序返回所有任务状态的值拷贝，调用方可无锁读取，不影响注册表内部数据。
// nil 接收者返回空切片，保证装配遗漏时调用方零 panic。
func (r *Registry) Snapshot() []Status {
	if r == nil {
		return []Status{}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Status, 0, len(r.order))
	for _, key := range r.order {
		if j, ok := r.jobs[key]; ok {
			out = append(out, *j)
		}
	}
	return out
}

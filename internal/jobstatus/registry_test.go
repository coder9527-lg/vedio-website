package jobstatus

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestRegisterOrderAndSnapshotIsolation 校验注册顺序保留，且 Snapshot 返回值拷贝、外部修改不污染内部状态。
func TestRegisterOrderAndSnapshotIsolation(t *testing.T) {
	r := New()
	r.Register(KeyRescan, Status{Name: "兜底扫描", Enabled: true, Interval: time.Hour})
	r.Register(KeyWatcher, Status{Name: "文件监听", Enabled: true, EventDriven: true})
	r.Register(KeyShareCleanup, Status{Name: "分享清理", Enabled: false})

	got := r.Snapshot()
	wantKeys := []string{KeyRescan, KeyWatcher, KeyShareCleanup}
	if len(got) != len(wantKeys) {
		t.Fatalf("任务数应为 %d，实际 %d", len(wantKeys), len(got))
	}
	for i, want := range wantKeys {
		if got[i].Key != want {
			t.Fatalf("第 %d 个任务 key 应为 %s，实际 %s", i, want, got[i].Key)
		}
	}

	// 篡改返回切片不应影响注册表内部
	got[0].Name = "被篡改"
	again := r.Snapshot()
	if again[0].Name != "兜底扫描" {
		t.Fatalf("Snapshot 应返回值拷贝，内部状态被污染: %v", again[0])
	}
}

// TestRecordSuccessUpdatesRunAndNextRun 校验成功埋点刷新上次/下次运行时间、结果、次数与错误清空。
func TestRecordSuccessUpdatesRunAndNextRun(t *testing.T) {
	r := New()
	interval := 30 * time.Second
	r.Register(KeyRescan, Status{Name: "兜底扫描", Enabled: true, Interval: interval})
	before := time.Now()

	r.RecordFailure(KeyRescan, "扫描失败")
	r.RecordSuccess(KeyRescan, "扫描完成，索引 10 个")

	got := r.Snapshot()[0]
	if got.RunCount != 2 {
		t.Fatalf("运行次数应为 2，实际 %d", got.RunCount)
	}
	if got.LastError != "" {
		t.Fatalf("成功后应清空错误，实际 %q", got.LastError)
	}
	if got.LastResult != "扫描完成，索引 10 个" {
		t.Fatalf("结果摘要不符: %q", got.LastResult)
	}
	if got.LastRun.Before(before) {
		t.Fatal("LastRun 应被刷新为当前时间附近")
	}
	wantNext := got.LastRun.Add(interval)
	if !got.NextRun.Equal(wantNext) {
		t.Fatalf("NextRun 应为 LastRun+Interval=%v，实际 %v", wantNext, got.NextRun)
	}
}

// TestRecordFailureKeepsLastResult 校验失败时保留上次成功结果，仅写错误。
func TestRecordFailureKeepsLastResult(t *testing.T) {
	r := New()
	r.Register(KeyShareCleanup, Status{Name: "分享清理", Enabled: true, Interval: time.Hour})
	r.RecordSuccess(KeyShareCleanup, "清理 2 条")
	r.RecordFailure(KeyShareCleanup, "数据库锁定")

	got := r.Snapshot()[0]
	if got.LastResult != "清理 2 条" {
		t.Fatalf("失败时应保留上次成功结果，实际 %q", got.LastResult)
	}
	if got.LastError != "数据库锁定" {
		t.Fatalf("错误信息不符: %q", got.LastError)
	}
	if got.RunCount != 2 {
		t.Fatalf("运行次数应为 2，实际 %d", got.RunCount)
	}
}

// TestEventDrivenHasNoNextRun 事件驱动/无周期任务埋点后 NextRun 必须保持零值。
func TestEventDrivenHasNoNextRun(t *testing.T) {
	r := New()
	r.Register(KeyWatcher, Status{Name: "文件监听", Enabled: true, EventDriven: true, Interval: 2 * time.Second})
	r.RecordSuccess(KeyWatcher, "目录存活检查正常")
	got := r.Snapshot()[0]
	if !got.NextRun.IsZero() {
		t.Fatalf("事件驱动任务 NextRun 应为零值，实际 %v", got.NextRun)
	}

	// 未运行过的任务 LastRun/NextRun 均为零值
	r.Register(KeyTranscodeReap, Status{Name: "转码回收", Enabled: true, Interval: 30 * time.Second})
	reap := r.Snapshot()[1]
	if !reap.LastRun.IsZero() || !reap.NextRun.IsZero() {
		t.Fatal("尚未运行的任务时间字段应为零值")
	}
}

// TestReregisterKeepsRuntimeStats 重复注册只更新静态信息，不清空运行统计。
func TestReregisterKeepsRuntimeStats(t *testing.T) {
	r := New()
	r.Register(KeyRescan, Status{Name: "旧名", Enabled: false, Interval: time.Minute})
	r.RecordSuccess(KeyRescan, "ok")
	// 启动后按当前配置重新登记
	r.Register(KeyRescan, Status{Name: "兜底扫描", Enabled: true, Interval: time.Hour})

	got := r.Snapshot()[0]
	if got.Name != "兜底扫描" || !got.Enabled || got.Interval != time.Hour {
		t.Fatalf("静态信息未更新: %+v", got)
	}
	if got.RunCount != 1 || got.LastResult != "ok" {
		t.Fatalf("重复注册不应清空运行统计: %+v", got)
	}
	if len(r.Snapshot()) != 1 {
		t.Fatal("重复注册同一 key 不应产生重复条目")
	}
}

// TestUnknownKeyAndNilSafe 未注册 key 埋点不 panic；nil 注册表所有方法均安全。
func TestUnknownKeyAndNilSafe(t *testing.T) {
	r := New()
	r.RecordSuccess("不存在", "x")
	r.RecordFailure("不存在", "y")
	if len(r.Snapshot()) != 0 {
		t.Fatal("未注册 key 不应产生条目")
	}

	var nilReg *Registry
	nilReg.Register(KeyRescan, Status{Name: "x"})
	nilReg.RecordSuccess(KeyRescan, "x")
	nilReg.RecordFailure(KeyRescan, "x")
	if got := nilReg.Snapshot(); len(got) != 0 {
		t.Fatalf("nil 注册表 Snapshot 应为空，实际 %d", len(got))
	}
}

// TestConcurrentRecordRace 在 -race 下验证并发埋点的线程安全。
func TestConcurrentRecordRace(t *testing.T) {
	r := New()
	r.Register(KeyRescan, Status{Name: "兜底扫描", Enabled: true, Interval: time.Second})
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if n%2 == 0 {
				r.RecordSuccess(KeyRescan, "ok")
			} else {
				r.RecordFailure(KeyRescan, "err")
			}
			_ = r.Snapshot()
		}(i)
	}
	wg.Wait()
	if got := r.Snapshot()[0]; got.RunCount != 50 {
		t.Fatalf("并发埋点后运行次数应为 50，实际 %d", got.RunCount)
	}
}

// TestStatusMarshalZeroTimeAsNull 从未运行/不适用的零值时间必须序列化为 null，
// 已运行的非零时间保留 RFC3339 字符串，避免接口吐出 0001-01-01 脏时间。
func TestStatusMarshalZeroTimeAsNull(t *testing.T) {
	fresh := Status{Key: KeyWatcher, Name: "文件监听", Enabled: true, EventDriven: true}
	raw, err := json.Marshal(fresh)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	s := string(raw)
	if !strings.Contains(s, `"lastRun":null`) || !strings.Contains(s, `"nextRun":null`) {
		t.Fatalf("零值时间应为 null，实际 %s", s)
	}
	if strings.Contains(s, "0001-01-01") {
		t.Fatalf("不得出现 Go 零值时间: %s", s)
	}

	r := New()
	r.Register(KeyRescan, Status{Name: "兜底扫描", Enabled: true, Interval: time.Hour})
	r.RecordSuccess(KeyRescan, "ok")
	runRaw, _ := json.Marshal(r.Snapshot()[0])
	runStr := string(runRaw)
	if strings.Contains(runStr, `"lastRun":null`) {
		t.Fatalf("已运行任务 lastRun 不应为 null: %s", runStr)
	}
	if !strings.Contains(runStr, `"nextRun":`) {
		t.Fatalf("周期任务应带 nextRun: %s", runStr)
	}
}

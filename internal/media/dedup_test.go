package media

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runDedupSync 启动检测并阻塞等待结束，返回最终状态快照。
func runDedupSync(t *testing.T, d *DedupScanner) DedupStatus {
	t.Helper()
	if _, err := d.StartDedup(); err != nil {
		t.Fatalf("StartDedup 返回错误: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := d.Status()
		if !st.Running {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("检测任务超时未结束: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestDedupEmptyLibrary 空库：任务正常结束、不 panic，报告为空切片而非 nil。
func TestDedupEmptyLibrary(t *testing.T) {
	lib, _ := newTestLibrary(t, nil)
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描空库失败: %v", err)
	}
	d := NewDedupScanner(lib, "")

	if d.HasRun() {
		t.Fatal("全新扫描器 HasRun 应为 false")
	}
	before := d.Status()
	if before.Running || before.Groups == nil || before.LowQuality == nil {
		t.Fatalf("从未检测时应返回 running=false 的空报告，得到 %+v", before)
	}

	st := runDedupSync(t, d)
	if st.Running || st.Total != 0 || len(st.Groups) != 0 || len(st.LowQuality) != 0 {
		t.Fatalf("空库报告异常: %+v", st)
	}
	if st.Groups == nil || st.LowQuality == nil {
		t.Fatal("结束报告切片应为非 nil 空切片")
	}
	if !d.HasRun() {
		t.Fatal("结束后 HasRun 应为 true")
	}
}

// TestDedupTrueDuplicatesDifferentNames 异名真重复命中同一内容级组，并给出可回收空间与链接素材。
func TestDedupTrueDuplicatesDifferentNames(t *testing.T) {
	content := strings.Repeat("真重复内容-block-", 200) // 远大于采样跨度，走头/中/尾采样
	lib, _ := newTestLibrary(t, map[string]string{
		"dir-a/收藏版.mp4": content,
		"dir-b/改名残留.mkv": content,
		"dir-c/独立视频.mp4": strings.Repeat("完全不同的另一段内容-", 200),
	})
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	d := NewDedupScanner(lib, "")

	st := runDedupSync(t, d)
	if len(st.Groups) != 1 {
		t.Fatalf("内容级重复组数 = %d，期望 1", len(st.Groups))
	}
	g := st.Groups[0]
	if len(g.Videos) != 2 {
		t.Fatalf("组成员数 = %d，期望 2", len(g.Videos))
	}
	if g.Videos[0].RelPath != "dir-a/收藏版.mp4" || g.Videos[1].RelPath != "dir-b/改名残留.mkv" {
		t.Errorf("组内未按 RelPath 升序: %s, %s", g.Videos[0].RelPath, g.Videos[1].RelPath)
	}
	// 两个异名成员名字确实不同，证明是内容级而非文件名口径
	if g.Videos[0].Name == g.Videos[1].Name {
		t.Error("异名重复用例的文件名不应相同")
	}
	wantReclaim := int64(len(content)) // (2-1) × Size
	if g.Reclaim != wantReclaim || g.Size != int64(len(content)) {
		t.Errorf("可回收 = %d 单文件 = %d，期望 reclaim=%d size=%d", g.Reclaim, g.Size, wantReclaim, len(content))
	}
}

// TestDedupSameSizeDifferentContent 同大小异内容必须被全量哈希排除，不产生内容级组。
func TestDedupSameSizeDifferentContent(t *testing.T) {
	// 两段等长但不同的长内容：采样块（头/中/尾）至少头部不同即可在采样阶段区分；
	// 即便采样碰巧相同，全量 SHA-256 也会排除。
	lib, _ := newTestLibrary(t, map[string]string{
		"a/x.mp4": strings.Repeat("A", 4096),
		"b/y.mp4": strings.Repeat("B", 4096),
	})
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	d := NewDedupScanner(lib, "")

	st := runDedupSync(t, d)
	if len(st.Groups) != 0 {
		t.Fatalf("同大小异内容不应成组，得到 %d 组", len(st.Groups))
	}
}

// TestDedupSmallFileSamplingFallback 小于采样跨度的文件走全字节兜底，仍能正确分组且不越界。
func TestDedupSmallFileSamplingFallback(t *testing.T) {
	lib, _ := newTestLibrary(t, map[string]string{
		"tiny-a.mp4": "small", // 5 字节，远小于 3×256KiB 跨度
		"tiny-b.mkv": "small",
		"tiny-c.mp4": "other",
	})
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	d := NewDedupScanner(lib, "")

	st := runDedupSync(t, d)
	if len(st.Groups) != 1 || len(st.Groups[0].Videos) != 2 {
		t.Fatalf("小文件兜底应得到 1 组 2 成员，得到 %+v", st.Groups)
	}
	// 直接校验采样兜底哈希：小文件哈希应等于全文件 SHA-256
	sum, err := sampleSHA256(filepath.Join(lib.root, "tiny-a.mp4"), 5)
	if err != nil {
		t.Fatalf("sampleSHA256 小文件失败: %v", err)
	}
	full, err := fullSHA256(filepath.Join(lib.root, "tiny-a.mp4"))
	if err != nil {
		t.Fatalf("fullSHA256 失败: %v", err)
	}
	if sum != full {
		t.Error("小文件采样兜底哈希应与全文件哈希一致")
	}
}

// TestDedupReadFailureSkipped 检测期间文件不可读：计 failed、记 lastError，任务不中断且其余报告正常。
func TestDedupReadFailureSkipped(t *testing.T) {
	content := strings.Repeat("可读重复内容-", 100)
	lib, root := newTestLibrary(t, map[string]string{
		"ok/a.mp4": content,
		"ok/b.mp4": content,
		"gone/c.mp4": strings.Repeat("将被删除-", 100),
	})
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	// 删除其中一个已索引文件，制造读取失败
	if err := os.Remove(filepath.Join(root, "gone/c.mp4")); err != nil {
		t.Fatalf("删除夹具文件失败: %v", err)
	}
	d := NewDedupScanner(lib, "")

	st := runDedupSync(t, d)
	if st.Running {
		t.Fatal("任务应已结束")
	}
	if st.Failed != 1 {
		t.Errorf("Failed = %d，期望 1", st.Failed)
	}
	if st.LastErr == "" || !strings.Contains(st.LastErr, "gone/c.mp4") {
		t.Errorf("LastErr 应包含失败文件路径，得到 %q", st.LastErr)
	}
	// 其余两个可读重复文件仍正常成组
	if len(st.Groups) != 1 || len(st.Groups[0].Videos) != 2 {
		t.Errorf("读取失败不应拖垮其余检测，groups=%+v", st.Groups)
	}
}

// TestDedupDeterministic 同库两次检测的报告完全一致（组序、成员序、低质量序确定）。
func TestDedupDeterministic(t *testing.T) {
	lib, _ := newTestLibrary(t, map[string]string{
		"z/a.mp4":  strings.Repeat("dup", 300),
		"a/b.mkv":  strings.Repeat("dup", 300),
		"m/c.mp4":  strings.Repeat("uniq-c", 300),
		"m/d.mkv":  strings.Repeat("uniq-d", 300),
	})
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	first := runDedupSync(t, NewDedupScanner(lib, ""))
	second := runDedupSync(t, NewDedupScanner(lib, ""))
	if len(first.Groups) != len(second.Groups) {
		t.Fatalf("两次组数不一致: %d vs %d", len(first.Groups), len(second.Groups))
	}
	for i := range first.Groups {
		if first.Groups[i].Hash != second.Groups[i].Hash {
			t.Errorf("组 %d 哈希顺序不稳定", i)
		}
	}
	if len(first.LowQuality) != len(second.LowQuality) {
		t.Fatalf("两次低质量条数不一致")
	}
	for i := range first.LowQuality {
		if first.LowQuality[i].Video.RelPath != second.LowQuality[i].Video.RelPath {
			t.Errorf("低质量顺序不稳定: %s vs %s", first.LowQuality[i].Video.RelPath, second.LowQuality[i].Video.RelPath)
		}
	}
}

// TestDedupConcurrentRejected 运行中再次启动返回 ErrDedupRunning，且不启动第二个任务。
func TestDedupConcurrentRejected(t *testing.T) {
	lib, _ := newTestLibrary(t, map[string]string{
		"a.mp4": strings.Repeat("x", 1024),
		"b.mp4": strings.Repeat("y", 1024),
	})
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	d := NewDedupScanner(lib, "")

	released := make(chan struct{})
	d.testHook = func() { <-released } // 阻塞后台任务直到测试释放，制造稳定运行窗口

	if _, err := d.StartDedup(); err != nil {
		t.Fatalf("首次启动失败: %v", err)
	}
	// 等待后台 goroutine 进入 testHook 阻塞点，确保 running 已稳定置位
	deadline := time.Now().Add(2 * time.Second)
	for !d.Status().Running && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if _, err := d.StartDedup(); !errors.Is(err, ErrDedupRunning) {
		t.Fatalf("运行中再次启动应返回 ErrDedupRunning，得到 %v", err)
	}
	if st := d.Status(); !st.Running {
		t.Fatal("任务应仍处于运行态")
	}
	close(released)
	// 直接等待收尾（不能再调 StartDedup），避免 goroutine 泄漏
	deadline = time.Now().Add(5 * time.Second)
	for d.Status().Running {
		if time.Now().After(deadline) {
			t.Fatal("任务释放后超时未结束")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestDedupLowQualityBaselineWithoutFFProbe 无 ffprobe 时仅按体积基线标记，且 ProbeUsed=false。
func TestDedupLowQualityBaselineWithoutFFProbe(t *testing.T) {
	lib, _ := newTestLibrary(t, map[string]string{
		"small.mp4": "tiny",                 // 命中体积过小
		"big.mp4":   strings.Repeat("z", 1024), // 同样小于 50MiB，也命中基线
	})
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	// 显式给一个不存在的 ffprobe 路径，LookPath 必然失败
	d := NewDedupScanner(lib, "/nonexistent/ffprobe-bin-xyz")

	st := runDedupSync(t, d)
	if st.ProbeUsed {
		t.Error("ffprobe 不可用时 ProbeUsed 应为 false")
	}
	if len(st.LowQuality) != 2 {
		t.Fatalf("基线应标记 2 个小文件，得到 %d", len(st.LowQuality))
	}
	for _, item := range st.LowQuality {
		if len(item.Reasons) != 1 || item.Reasons[0] != ReasonSmallSize {
			t.Errorf("无 ffprobe 时应只有「体积过小」原因，得到 %+v", item.Reasons)
		}
	}
}

// TestDedupLowQualityThresholdConstants 锁定阈值常量，防止静默漂移。
func TestDedupLowQualityThresholdConstants(t *testing.T) {
	if smallFileThreshold != 50*1024*1024 {
		t.Errorf("小文件阈值 = %d，期望 50MiB", smallFileThreshold)
	}
	if lowHeightThreshold != 480 {
		t.Errorf("高度阈值 = %d，期望 480", lowHeightThreshold)
	}
	if shortDurationSeconds != 60 {
		t.Errorf("时长阈值 = %v，期望 60", shortDurationSeconds)
	}
	if dedupBlockSize != 256*1024 {
		t.Errorf("采样块大小 = %d，期望 256KiB", dedupBlockSize)
	}
}

// TestSampleSHA256LargeFileBlocks 大文件采样读取头/中/尾且内容差异能被区分。
func TestSampleSHA256LargeFileBlocks(t *testing.T) {
	_, root := newTestLibrary(t, nil)
	p := filepath.Join(root, "large.bin")
	// 构造大于采样跨度的文件：中间块与另一文件不同
	size := int(dedupBlockSize)*3 + 100
	base := make([]byte, size)
	for i := range base {
		base[i] = 'A'
	}
	if err := os.WriteFile(p, base, 0o644); err != nil {
		t.Fatalf("写文件失败: %v", err)
	}
	h1, err := sampleSHA256(p, int64(size))
	if err != nil {
		t.Fatalf("采样哈希失败: %v", err)
	}
	// 改动中间采样块中心一个字节（确保落在中部 256KiB 块覆盖范围内），采样哈希应变化
	midOff := (int64(size)-dedupBlockSize*3)/2 + dedupBlockSize/2
	base[midOff] = 'B'
	if err := os.WriteFile(p, base, 0o644); err != nil {
		t.Fatalf("改写文件失败: %v", err)
	}
	h2, err := sampleSHA256(p, int64(size))
	if err != nil {
		t.Fatalf("二次采样哈希失败: %v", err)
	}
	if h1 == h2 {
		t.Error("中间块内容变化应导致采样哈希变化")
	}
}

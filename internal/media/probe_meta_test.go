package media

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestProbeVideoMetaWithRealFFProbe 在本机装有 ffmpeg/ffprobe 时验证 height+duration 联合解析；
// CI/低配 NAS 无该工具时自动跳过，对应 AC#15 的静默降级由 dedup 测试覆盖。
func TestProbeVideoMetaWithRealFFProbe(t *testing.T) {
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("环境无 ffprobe，跳过真实增强探测测试")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("环境无 ffmpeg，无法生成测试视频，跳过")
	}
	_ = ffmpeg

	root := t.TempDir()
	// 生成一个 2 秒、320x240 的最小 MP4：高度 240 < 480、时长 2s < 60s，应同时命中两个增强原因
	path := filepath.Join(root, "low.mp4")
	gen := exec.Command(ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=15",
		"-t", "2", "-pix_fmt", "yuv420p", path,
	)
	if out, gerr := gen.CombinedOutput(); gerr != nil {
		t.Skipf("生成测试视频失败（环境可能缺 lavfi），跳过: %v\n%s", gerr, out)
	}

	meta, err := ProbeVideoMeta(ffprobe, path)
	if err != nil {
		t.Fatalf("ProbeVideoMeta 返回错误: %v", err)
	}
	if meta.Height != 240 {
		t.Errorf("Height = %d，期望 240", meta.Height)
	}
	if meta.Duration < 1.5 || meta.Duration > 2.5 {
		t.Errorf("Duration = %v，期望约 2 秒", meta.Duration)
	}

	// 端到端：DedupScanner 启用真实 ffprobe 后应给出分辨率/时长增强原因
	lib, _ := newTestLibrary(t, map[string]string{"low.mp4": ""})
	// newTestLibrary 会写入占位内容，这里用真实 MP4 覆盖其夹具文件
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取生成视频失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lib.root, "low.mp4"), raw, 0o644); err != nil {
		t.Fatalf("覆盖夹具失败: %v", err)
	}
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	d := NewDedupScanner(lib, ffprobe)
	st := runDedupSync(t, d)
	if !st.ProbeUsed {
		t.Fatal("ffprobe 可用时 ProbeUsed 应为 true")
	}
	if len(st.LowQuality) != 1 {
		t.Fatalf("低质量条数 = %d，期望 1", len(st.LowQuality))
	}
	reasons := st.LowQuality[0].Reasons
	want := map[string]bool{ReasonSmallSize: false, ReasonLowHeight: false, ReasonShortLength: false}
	for _, r := range reasons {
		if _, ok := want[r]; ok {
			want[r] = true
		}
	}
	if !want[ReasonLowHeight] || !want[ReasonShortLength] {
		t.Errorf("应同时命中分辨率与时长原因，得到 %+v", reasons)
	}
}

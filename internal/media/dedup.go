package media

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"sort"
	"sync"
	"time"
)

// 片库重复与低质量检测的包内硬编码阈值（REQ-005：不为阈值新增配置项）。
const (
	// smallFileThreshold 零依赖基线：低于该字节数标记「体积过小」。
	smallFileThreshold int64 = 50 * 1024 * 1024 // 50MiB
	// lowHeightThreshold 视频流高度低于该值标记「分辨率过低」（480p 下沿）。
	lowHeightThreshold = 480
	// shortDurationSeconds 容器时长低于该秒数标记「时长过短」。
	shortDurationSeconds = 60.0
	// dedupBlockSize 头/中/尾采样块大小，每块固定 256KiB。
	dedupBlockSize int64 = 256 * 1024
)

// 检测阶段标识，供前端展示当前所处步骤。
const (
	DedupStageSampling = "sampling" // 固定块采样哈希
	DedupStageFullHash = "fullhash" // 候选全文件 SHA-256
	DedupStageLowQuality = "lowquality" // 低质量判定（含可选 ffprobe）
)

// 低质量原因标签，同一文件可同时命中多个。
const (
	ReasonSmallSize   = "体积过小"
	ReasonLowHeight   = "分辨率低于480p"
	ReasonShortLength = "时长不足60秒"
)

// ErrDedupRunning 在已有检测任务运行时再次启动返回。
var ErrDedupRunning = errors.New("片库检测任务正在运行中")

// DedupGroup 是经三级漏斗确认的内容级重复组（全文件 SHA-256 一致）。
type DedupGroup struct {
	Hash     string   `json:"hash"`              // 组内全文件 SHA-256（十六进制）
	Size     int64    `json:"size"`              // 单文件字节数（同组必然相等）
	Reclaim  int64    `json:"reclaim"`           // 可回收空间 ≈ (N-1)×Size
	Videos   []*Video `json:"videos"`            // 组内成员，按 RelPath 升序
}

// LowQualityItem 是一个命中低质量规则的视频及其原因标签。
type LowQualityItem struct {
	Video   *Video   `json:"video"`
	Reasons []string `json:"reasons"`
}

// DedupStatus 是一次片库检测任务的进度快照与报告（线程安全复制，可直接 JSON 序列化）。
type DedupStatus struct {
	Running    bool             `json:"running"`
	Total      int              `json:"total"`
	Done       int              `json:"done"`              // 已完成采样哈希的文件数
	Failed     int              `json:"failed"`            // 读取/探测失败的文件数（不中断任务）
	Current    string           `json:"current,omitempty"` // 当前处理文件名
	Stage      string           `json:"stage,omitempty"`   // sampling/fullhash/lowquality
	ProbeUsed  bool             `json:"probeUsed"`         // 本次任务是否启用了 ffprobe 增强
	StartedAt  string           `json:"startedAt,omitempty"`
	FinishedAt string           `json:"finishedAt,omitempty"`
	LastErr    string           `json:"lastError,omitempty"`
	Groups     []DedupGroup     `json:"groups"`     // 内容级重复组
	LowQuality []LowQualityItem `json:"lowQuality"` // 低质量可疑文件
}

// DedupScanner 编排「全库内容级重复检测 + 低质量识别」：内存单任务模型，
// 同一时刻只允许一个任务，状态可轮询；进程重启即清零，与 BulkScraper 模型一致。
type DedupScanner struct {
	library    *Library
	ffprobeBin string

	// testHook 仅供同包测试注入：在后台 goroutine 入口、置 running 后调用，
	// 用于制造稳定的运行窗口验证 409 互斥；生产路径为 nil。
	testHook func()

	mu      sync.Mutex
	running bool
	hasRun  bool // 是否曾启动过任务（区分「从未检测」空态与「已完成但无命中」）
	status  DedupStatus
}

// NewDedupScanner 创建片库检测编排器。ffprobe 可用性在运行期通过 LookPath 探测，
// 不在这里固定，允许测试与运行环境注入不同路径。
func NewDedupScanner(library *Library, ffprobeBin string) *DedupScanner {
	return &DedupScanner{library: library, ffprobeBin: ffprobeBin}
}

// SetFFProbeBin 覆写 ffprobe 可执行文件路径（装配层注入配置用）。
func (d *DedupScanner) SetFFProbeBin(bin string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ffprobeBin = bin
}

// StartDedup 启动一个后台检测 goroutine。已有任务运行时返回 ErrDedupRunning（HTTP 层映射 409）。
// 任务启动时快照视频列表，运行期间新增/删除的文件不影响本次任务。
func (d *DedupScanner) StartDedup() (DedupStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.running {
		return d.snapshotLocked(), ErrDedupRunning
	}

	videos := d.library.List()
	probeAvail := false
	if d.ffprobeBin != "" {
		if _, perr := exec.LookPath(d.ffprobeBin); perr == nil {
			probeAvail = true
		}
	}
	d.running = true
	d.hasRun = true
	d.status = DedupStatus{
		Running:   true,
		Total:     len(videos),
		Stage:     DedupStageSampling,
		ProbeUsed: probeAvail,
		Groups:    make([]DedupGroup, 0),
		LowQuality: make([]LowQualityItem, 0),
		StartedAt: time.Now().Format(time.RFC3339),
	}
	go d.run(videos, probeAvail)
	return d.snapshotLocked(), nil
}

// Status 返回当前/最近一次任务快照；从未启动时返回 running=false 的空报告。
func (d *DedupScanner) Status() DedupStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.hasRun {
		return DedupStatus{
			Running:    false,
			Groups:     make([]DedupGroup, 0),
			LowQuality: make([]LowQualityItem, 0),
		}
	}
	return d.snapshotLocked()
}

// HasRun 区分「从未检测」与「已完成（含零命中）」两种空态，供页面渲染。
func (d *DedupScanner) HasRun() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hasRun
}

// run 是任务主体：采样 → 全量哈希 → 低质量，单文件失败只计数并跳过。
func (d *DedupScanner) run(videos []*Video, probeAvail bool) {
	if d.testHook != nil {
		d.testHook()
	}

	// 第一级（大小预筛）在采样阶段顺手完成：按 Size 分组，唯一 size 的文件不可能重复，
	// 无需参与采样哈希比对；但所有文件仍要采样/读取以统计失败与驱动进度。
	type sample struct {
		v    *Video
		hash string
	}
	bySize := make(map[int64][]sample)
	lowQuality := make([]LowQualityItem, 0)

	// videoByID 供全量哈希阶段回找 Video 指针。
	videoByID := make(map[string]*Video, len(videos))

	for _, v := range videos {
		d.setCurrent(v.Name, DedupStageSampling)
		videoByID[v.ID] = v

		sum, err := sampleSHA256(v.AbsPath(), v.Size)
		if err != nil {
			d.recordFailure(v, err)
			continue
		}
		bySize[v.Size] = append(bySize[v.Size], sample{v: v, hash: sum})
		d.bumpDone()
	}

	// 第二级：仅对「同 size 且采样哈希相同」的候选做全文件 SHA-256（第三级）。
	fullByHash := make(map[string][]*Video)
	for _, group := range bySize {
		if len(group) < 2 {
			continue // 唯一 size：第一级漏斗直接排除
		}
		// 同 size 内按采样哈希再分桶
		bySample := make(map[string][]*Video)
		for _, s := range group {
			bySample[s.hash] = append(bySample[s.hash], s.v)
		}
		for _, candidates := range bySample {
			if len(candidates) < 2 {
				continue
			}
			for _, v := range candidates {
				d.setCurrent(v.Name, DedupStageFullHash)
				sum, err := fullSHA256(v.AbsPath())
				if err != nil {
					d.recordFailure(v, err)
					continue
				}
				fullByHash[sum] = append(fullByHash[sum], v)
			}
		}
	}

	groups := make([]DedupGroup, 0)
	for hash, members := range fullByHash {
		if len(members) < 2 {
			continue
		}
		sort.Slice(members, func(i, j int) bool { return members[i].RelPath < members[j].RelPath })
		size := members[0].Size
		groups = append(groups, DedupGroup{
			Hash:    hash,
			Size:    size,
			Reclaim: int64(len(members)-1) * size,
			Videos:  members,
		})
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Reclaim != groups[j].Reclaim {
			return groups[i].Reclaim > groups[j].Reclaim
		}
		if groups[i].Size != groups[j].Size {
			return groups[i].Size > groups[j].Size
		}
		return groups[i].Videos[0].RelPath < groups[j].Videos[0].RelPath
	})

	// 低质量判定：零依赖 size 基线 + 可选 ffprobe 增强，逐文件独立、失败静默降级。
	for _, v := range videos {
		d.setCurrent(v.Name, DedupStageLowQuality)
		reasons := make([]string, 0, 3)
		if v.Size < smallFileThreshold {
			reasons = append(reasons, ReasonSmallSize)
		}
		if probeAvail {
			meta, err := ProbeVideoMeta(d.ffprobeBinLocked(), v.AbsPath())
			if err == nil {
				if meta.Height > 0 && meta.Height < lowHeightThreshold {
					reasons = append(reasons, ReasonLowHeight)
				}
				if meta.Duration > 0 && meta.Duration < shortDurationSeconds {
					reasons = append(reasons, ReasonShortLength)
				}
			}
			// ffprobe 单文件失败：静默降级，仅保留基线结果，不刷错误计数。
		}
		if len(reasons) > 0 {
			lowQuality = append(lowQuality, LowQualityItem{Video: v, Reasons: reasons})
		}
	}
	sort.Slice(lowQuality, func(i, j int) bool {
		return lowQuality[i].Video.RelPath < lowQuality[j].Video.RelPath
	})

	d.mu.Lock()
	d.running = false
	d.status.Running = false
	d.status.Current = ""
	d.status.Stage = ""
	d.status.Groups = groups
	d.status.LowQuality = lowQuality
	d.status.FinishedAt = time.Now().Format(time.RFC3339)
	d.mu.Unlock()
}

// ffprobeBinLocked 读取当前 ffprobe 路径（SetFFProbeBin 可能在测试中改写）。
func (d *DedupScanner) ffprobeBinLocked() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ffprobeBin
}

// setCurrent 更新当前处理文件与阶段。
func (d *DedupScanner) setCurrent(name, stage string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.Current = name
	d.status.Stage = stage
}

// bumpDone 推进已完成采样计数。
func (d *DedupScanner) bumpDone() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.Done++
}

// recordFailure 记录一次文件级失败：计数 +1 并保留最新错误，任务整体继续。
func (d *DedupScanner) recordFailure(v *Video, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.Failed++
	d.status.LastErr = v.RelPath + ": " + err.Error()
}

// snapshotLocked 复制状态，调用方必须持有 d.mu。
func (d *DedupScanner) snapshotLocked() DedupStatus {
	return d.status
}

// sampleSHA256 计算头/中/尾三块固定采样的 SHA-256。
// 文件小于三块采样跨度时，对实际可读字节做一次性全量兜底，绝不越界读取。
func sampleSHA256(path string, size int64) (string, error) {
	h := sha256.New()
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	span := dedupBlockSize * 3
	if size <= span {
		// 小文件兜底：读实际全部字节，ReadAll 到 EOF 自然终止，不存在越界。
		if _, err := io.Copy(h, f); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}

	// 三块起点：头部 0、中部居中、尾部贴齐文件末尾。
	offsets := []int64{
		0,
		(size - span) / 2,
		size - dedupBlockSize,
	}
	buf := make([]byte, dedupBlockSize)
	for _, off := range offsets {
		if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
			return "", err
		}
		h.Write(buf)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fullSHA256 对整个文件流式计算 SHA-256，避免一次性读入大文件。
func fullSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

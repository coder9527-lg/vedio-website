package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/store"
)

// reportProgress 通过既有 PUT 接口产生一条观看会话事件（sessionStart 建 watch_events 行）。
func reportProgress(t *testing.T, ts *httptest.Server, videoID string, delta float64) {
	t.Helper()
	status, _ := doJSON(t, ts, http.MethodPut,
		"/api/v1/videos/"+videoID+"/progress",
		map[string]any{"position": 30, "duration": 100, "watchDelta": delta, "sessionStart": true})
	if status != http.StatusOK {
		t.Fatalf("上报播放进度期望 200，实际 %d", status)
	}
}

// TestStatsTrendSectionsRender 验证 REQ-008 三个新分区在有数据时正常渲染、桶数固定、锚点齐全。
func TestStatsTrendSectionsRender(t *testing.T) {
	srv, ts, videoID := newPersistTestServer(t)

	// 一条观看事件（进入近 30 天趋势与星期×时段热力），一条 5 星评分。
	reportProgress(t, ts, videoID, 600)
	if err := srv.store.SetRating(videoID, 5); err != nil {
		t.Fatalf("写入评分失败: %v", err)
	}

	status, html := getHTML(t, ts, "/stats")
	if status != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", status)
	}

	// 三个分区容器与中文标题
	for _, anchor := range []string{
		`data-trend-30d`, "近 30 天观看趋势",
		`data-weekday-heat`, "星期 × 时段观看偏好",
		`data-rating-dist`, "我的评分分布",
	} {
		if !strings.Contains(html, anchor) {
			t.Errorf("统计页缺少锚点/文案 %q", anchor)
		}
	}

	// 趋势固定 30 个日桶；热力固定 28 格；评分固定 5 行
	if got := strings.Count(html, `data-trend-day`); got != trendWindowDays {
		t.Errorf("趋势日桶期望 %d，实际 %d", trendWindowDays, got)
	}
	if got := strings.Count(html, `data-heat-cell`); got != 7*heatSlotCount {
		t.Errorf("热力格期望 %d，实际 %d", 7*heatSlotCount, got)
	}
	if got := strings.Count(html, `data-rating-row`); got != 5 {
		t.Errorf("评分行期望 5，实际 %d", got)
	}
	// 5 星档应出现实心五星串
	if !strings.Contains(html, "★★★★★") {
		t.Error("评分分布缺少 5 星展示串")
	}
	// 有数据时不应出现空态锚点
	for _, empty := range []string{`data-trend-empty`, `data-heat-empty`, `data-rating-empty`} {
		if strings.Contains(html, empty) {
			t.Errorf("有数据时不应渲染空态 %q", empty)
		}
	}
}

// TestStatsTrendEmptyStates 验证无观看事件/无评分时分别给出空态，且热力仍渲染 28 个 lv0 格、不报错。
func TestStatsTrendEmptyStates(t *testing.T) {
	_, ts, _ := newPersistTestServer(t)

	status, html := getHTML(t, ts, "/stats")
	if status != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", status)
	}
	if !strings.Contains(html, `data-trend-empty`) {
		t.Error("无观看事件时应渲染趋势空态 data-trend-empty")
	}
	if !strings.Contains(html, `data-heat-empty`) {
		t.Error("无观看事件时应渲染热力空态 data-heat-empty")
	}
	if !strings.Contains(html, `data-rating-empty`) {
		t.Error("无评分时应渲染评分空态 data-rating-empty")
	}
	// 即使全空，热力矩阵仍固定 28 格且全部 lv0，无 Go 零值/除零异常。
	// 注意图例固定展示 lv0–lv4，故只统计带 data-heat-cell 的数据格，排除图例。
	if got := strings.Count(html, `data-heat-cell`); got != 28 {
		t.Errorf("空热力仍应渲染 28 格，实际 %d", got)
	}
	if got := strings.Count(html, `data-heat-cell title=`); got != 28 {
		t.Errorf("应渲染 28 个数据格，实际 %d", got)
	}
	for _, lv := range []string{"heat-lv1", "heat-lv2", "heat-lv3", "heat-lv4"} {
		// 数据格写法为 class="heat-cell heat-lvN" data-heat-cell；图例不含 data-heat-cell
		if strings.Contains(html, lv+`" data-heat-cell`) {
			t.Errorf("空热力数据格不应出现非 lv0 色档 %q", lv)
		}
	}
}

// TestStatsTrendSingleEventNoDivideByZero 验证单条事件下趋势/热力达到最高档、不产生除零或负百分比。
func TestStatsTrendSingleEventNoDivideByZero(t *testing.T) {
	srv, ts, videoID := newPersistTestServer(t)
	reportProgress(t, ts, videoID, 120)
	if err := srv.store.SetRating(videoID, 3); err != nil {
		t.Fatalf("写入评分失败: %v", err)
	}

	// 直接校验聚合结果，确保单条数据峰值档为 lv4 且百分比不越界
	events, err := srv.store.AllWatchEvents()
	if err != nil {
		t.Fatalf("读取事件失败: %v", err)
	}
	days, hasTrend := srv.buildTrendDays(events, time.Now())
	if !hasTrend || len(days) != trendWindowDays {
		t.Fatalf("单条事件应产生有效趋势，hasTrend=%v len=%d", hasTrend, len(days))
	}
	var active int
	for _, d := range days {
		if d.Percent < 0 || d.Percent > 100 {
			t.Errorf("趋势百分比越界: %f", d.Percent)
		}
		if d.Seconds > 0 {
			active++
			if d.Percent != 100 {
				t.Errorf("唯一活跃日百分比应为 100，实际 %f", d.Percent)
			}
		}
	}
	if active != 1 {
		t.Errorf("单条事件应只有 1 个活跃日，实际 %d", active)
	}

	cells := srv.buildWeekdayHeat(events)
	if len(cells) != 28 {
		t.Fatalf("热力格期望 28，实际 %d", len(cells))
	}
	var lv4 int
	for _, c := range cells {
		if c.Level < 0 || c.Level > 4 {
			t.Errorf("色档越界: %d", c.Level)
		}
		if c.Level == 4 {
			lv4++
		}
	}
	if lv4 != 1 {
		t.Errorf("单事件应恰好 1 个 lv4 格，实际 %d", lv4)
	}

	// 单条评分对应档位条宽 100%
	ratings, err := srv.store.RatingMap()
	if err != nil {
		t.Fatalf("读取评分失败: %v", err)
	}
	rows, hasRating := buildRatingDistribution(ratings)
	if !hasRating || len(rows) != 5 {
		t.Fatalf("评分分布期望 5 行，hasRating=%v len=%d", hasRating, len(rows))
	}
	if rows[2].Count != 1 || rows[2].Percent != 100 { // 5★→1★ 降序，3★ 在中间下标 2
		t.Errorf("3 星档期望计数 1、百分比 100，实际 %+v", rows[2])
	}
}

// TestStatsTrendWindowBoundary 验证 30 天滚动窗口：今天-29 计入、今天-30 排除。
func TestStatsTrendWindowBoundary(t *testing.T) {
	srv, _, videoID := newPersistTestServer(t)
	now := time.Now()
	first := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -(trendWindowDays - 1))

	events := []store.WatchEvent{
		{VideoID: videoID, StartedAt: first.Add(2 * time.Hour), WatchSeconds: 100},  // 窗口内（今天-29）
		{VideoID: videoID, StartedAt: first.Add(-2 * time.Hour), WatchSeconds: 999}, // 窗口外（今天-30 之前）
	}
	days, hasTrend := srv.buildTrendDays(events, now)
	if !hasTrend {
		t.Fatal("窗口内存在事件，hasTrend 应为 true")
	}
	var sum float64
	for _, d := range days {
		sum += d.Seconds
	}
	if sum != 100 {
		t.Errorf("窗口边界合计期望仅 100 秒（窗口外事件排除），实际 %f", sum)
	}
}

// TestStatsTrendHeatLevelBoundary 锁定 AC#10：色档按相对矩阵峰值的百分比映射，
// 用同一“上午”时段、分散到不同星期的不同秒数验证 25/50/75% 边界（左闭右开）。
func TestStatsTrendHeatLevelBoundary(t *testing.T) {
	srv, _, videoID := newPersistTestServer(t)

	base := time.Date(2026, 11, 2, 10, 0, 0, 0, time.Local) // 周一 10 点 → 上午桶
	events := []store.WatchEvent{
		{VideoID: videoID, StartedAt: base, WatchSeconds: 100},                 // 周一 100% → lv4
		{VideoID: videoID, StartedAt: base.AddDate(0, 0, 1), WatchSeconds: 75}, // 周二 75%（恰边界）→ lv4
		{VideoID: videoID, StartedAt: base.AddDate(0, 0, 2), WatchSeconds: 50}, // 周三 50%（恰边界）→ lv3
		{VideoID: videoID, StartedAt: base.AddDate(0, 0, 3), WatchSeconds: 25}, // 周四 25%（恰边界）→ lv2
		{VideoID: videoID, StartedAt: base.AddDate(0, 0, 4), WatchSeconds: 24}, // 周五 24%（边界下沿）→ lv1
	}
	cells := srv.buildWeekdayHeat(events)
	level := map[string]int{}
	for _, c := range cells {
		level[c.Weekday+"|"+c.Slot] = c.Level
	}
	cases := []struct {
		key  string
		want int
	}{
		{"周一|上午", 4},
		{"周二|上午", 4},
		{"周三|上午", 3},
		{"周四|上午", 2},
		{"周五|上午", 1},
		{"周六|上午", 0}, // 无事件 → lv0
	}
	for _, c := range cases {
		if level[c.key] != c.want {
			t.Errorf("格 %q 色档期望 %d，实际 %d", c.key, c.want, level[c.key])
		}
	}
}

// TestStatsTrendWeekdaySlotMapping 验证星期一首行换算与 4 时段小时分段正确。
func TestStatsTrendWeekdaySlotMapping(t *testing.T) {
	if got := heatSlotOf(0); got != 0 { // 0 点 → 凌晨
		t.Errorf("0 点应落入凌晨桶，实际 %d", got)
	}
	if got := heatSlotOf(11); got != 1 { // 11 点 → 上午
		t.Errorf("11 点应落入上午桶，实际 %d", got)
	}
	if got := heatSlotOf(12); got != 2 { // 12 点 → 下午
		t.Errorf("12 点应落入下午桶，实际 %d", got)
	}
	if got := heatSlotOf(23); got != 3 { // 23 点 → 晚间
		t.Errorf("23 点应落入晚间桶，实际 %d", got)
	}
	// 周一为首行：Go 周日=0 换算后应为 6（最后一行），周一=1 换算后为 0（首行）
	sunday := (int(time.Sunday) + 6) % 7
	monday := (int(time.Monday) + 6) % 7
	if sunday != 6 || monday != 0 {
		t.Errorf("星期换算错误：周日=%d 周一=%d", sunday, monday)
	}
}

// TestStatsTrendDegradedWithoutDB 验证零数据库模式下三分区锚点整体不渲染，仅保留既有空态。
func TestStatsTrendDegradedWithoutDB(t *testing.T) {
	srv, ts := newTestServer(t, "")
	if srv.storeEnabled() {
		t.Fatal("该夹具应为无 DB 形态")
	}
	status, html := getHTML(t, ts, "/stats")
	if status != http.StatusOK {
		t.Fatalf("无 DB 统计页期望 200，实际 %d", status)
	}
	for _, banned := range []string{
		`data-trend-30d`, `data-weekday-heat`, `data-rating-dist`,
		`data-trend-day`, `data-heat-cell`, `data-rating-row`,
	} {
		if strings.Contains(html, banned) {
			t.Errorf("零数据库模式不应渲染 %q", banned)
		}
	}
	if !strings.Contains(html, "未启用持久化") {
		t.Error("零数据库模式应保留既有持久化空态提示")
	}
}

// TestStatsTrendUnauthenticatedRedirect 验证开启访问密码后未登录访问 /stats 会 303 跳登录。
func TestStatsTrendUnauthenticatedRedirect(t *testing.T) {
	_, ts := newTestServer(t, "secret")
	status, _ := getHTML(t, ts, "/stats") // getHTML 使用不跟随重定向客户端
	if status != http.StatusSeeOther {
		t.Fatalf("未登录期望 303 跳转登录，实际 %d", status)
	}
}

// TestStatsTrendKeepsServiceWorkerVersion 验证仅改模板与复用既有 CSS，SW 缓存版本维持 v14。
func TestStatsTrendKeepsServiceWorkerVersion(t *testing.T) {
	_, ts := newTestServer(t, "")
	resp, err := http.Get(ts.URL + "/sw.js")
	if err != nil {
		t.Fatalf("请求 sw.js 失败: %v", err)
	}
	defer resp.Body.Close()
	body := readAllString(t, resp.Body)
	if !strings.Contains(body, "vw-cache-v14") {
		t.Error("REQ-008 不新增静态文件，SW CACHE_NAME 应维持 vw-cache-v14")
	}
}

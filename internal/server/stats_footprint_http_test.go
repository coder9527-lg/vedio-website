package server

import (
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/store"
)

// addFootprintFixture 写入两部带 NFO（导演/演员）的视频并重扫，返回 相对路径 → 视频 ID。
// 甲片：导演甲 / 演员甲；乙片：导演甲+导演乙 / 演员甲+演员乙。
func addFootprintFixture(t *testing.T, srv *Server) map[string]string {
	t.Helper()
	root := srv.library.Root()
	files := []struct{ file, nfo string }{
		{"fp-one.mp4", `<movie><title>甲片</title><director>导演甲</director><actor><name>演员甲</name></actor></movie>`},
		{"fp-two.mp4", `<movie><title>乙片</title><director>导演甲</director><director>导演乙</director>` +
			`<actor><name>演员甲</name></actor><actor><name>演员乙</name></actor></movie>`},
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(root, f.file), []byte("fake"), 0o644); err != nil {
			t.Fatalf("写视频失败: %v", err)
		}
		nfoPath := filepath.Join(root, strings.TrimSuffix(f.file, ".mp4")+".nfo")
		if err := os.WriteFile(nfoPath, []byte(f.nfo), 0o644); err != nil {
			t.Fatalf("写 NFO 失败: %v", err)
		}
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatalf("重扫失败: %v", err)
	}
	ids := map[string]string{}
	for _, v := range srv.library.List() {
		ids[v.RelPath] = v.ID
	}
	return ids
}

// TestStatsPersonTopAggregation 验证导演/演员按累计观看秒数聚合并排序、参与片数正确。
func TestStatsPersonTopAggregation(t *testing.T) {
	srv, _, _ := newPersistTestServer(t)
	ids := addFootprintFixture(t, srv)

	events := []store.WatchEvent{
		{VideoID: ids["fp-one.mp4"], WatchSeconds: 100},
		{VideoID: ids["fp-two.mp4"], WatchSeconds: 300},
	}
	directors, actors := srv.buildPersonTop(events)

	if len(directors) != 2 {
		t.Fatalf("应有 2 位导演，实际 %d", len(directors))
	}
	if directors[0].Name != "导演甲" || directors[0].Seconds != 400 || directors[0].Videos != 2 {
		t.Errorf("导演甲应累计 400 秒 / 2 部，实际 %+v", directors[0])
	}
	if math.Abs(directors[0].Percent-100) > 0.01 || math.Abs(directors[1].Percent-75) > 0.01 {
		t.Errorf("导演条宽百分比应为 100/75，实际 %v/%v", directors[0].Percent, directors[1].Percent)
	}
	if directors[1].Name != "导演乙" || directors[1].Seconds != 300 || directors[1].Videos != 1 {
		t.Errorf("导演乙应累计 300 秒 / 1 部，实际 %+v", directors[1])
	}
	if !strings.HasPrefix(directors[0].URL, "/person/") {
		t.Errorf("人物链接应指向 /person/，实际 %q", directors[0].URL)
	}

	if len(actors) != 2 || actors[0].Name != "演员甲" || actors[0].Seconds != 400 {
		t.Fatalf("演员聚合不符: %+v", actors)
	}
}

// TestStatsPersonTopSkipsNoMetadata 验证无元信息的视频不计入人物统计。
func TestStatsPersonTopSkipsNoMetadata(t *testing.T) {
	srv, _, videoID := newPersistTestServer(t) // movie.mp4 无 NFO

	directors, actors := srv.buildPersonTop([]store.WatchEvent{{VideoID: videoID, WatchSeconds: 600}})
	if len(directors) != 0 || len(actors) != 0 {
		t.Fatalf("无元信息不应产生人物统计，实际 导演 %d / 演员 %d", len(directors), len(actors))
	}
}

// TestStatsSessionDistributionBuckets 验证 5 个固定时长桶的边界与计数。
func TestStatsSessionDistributionBuckets(t *testing.T) {
	srv, _, videoID := newPersistTestServer(t)

	events := []store.WatchEvent{
		{VideoID: videoID, WatchSeconds: 5 * 60},
		{VideoID: videoID, WatchSeconds: 25 * 60},
		{VideoID: videoID, WatchSeconds: 45 * 60},
		{VideoID: videoID, WatchSeconds: 90 * 60},
		{VideoID: videoID, WatchSeconds: 300 * 60},
	}
	buckets, ok := srv.buildSessionDistribution(events)
	if !ok || len(buckets) != 5 {
		t.Fatalf("应有 5 个桶，ok=%v len=%d", ok, len(buckets))
	}
	wantKeys := []string{"lt15", "15to30", "30to60", "60to120", "gte120"}
	for i, b := range buckets {
		if b.Key != wantKeys[i] {
			t.Errorf("第 %d 桶 key 期望 %s，实际 %s", i, wantKeys[i], b.Key)
		}
		if b.Count != 1 {
			t.Errorf("桶 %s 计数期望 1，实际 %d", b.Key, b.Count)
		}
		if math.Abs(b.Percent-100) > 0.01 {
			t.Errorf("桶 %s 条宽期望 100%%，实际 %v", b.Key, b.Percent)
		}
	}
}

// TestStatsOnThisDayDedupAndOrder 验证往年今日只取往年同月同日、按视频+年份去重、年份降序。
func TestStatsOnThisDayDedupAndOrder(t *testing.T) {
	srv, _, _ := newPersistTestServer(t)
	ids := addFootprintFixture(t, srv)

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.Local)
	lastYear := time.Date(2025, 12, 13, 20, 0, 0, 0, time.Local)
	twoYears := time.Date(2024, 12, 13, 9, 0, 0, 0, time.Local)
	events := []store.WatchEvent{
		{VideoID: ids["fp-one.mp4"], StartedAt: lastYear, WatchSeconds: 100},
		{VideoID: ids["fp-one.mp4"], StartedAt: lastYear.Add(2 * time.Hour), WatchSeconds: 50}, // 同年同日重复会话
		{VideoID: ids["fp-two.mp4"], StartedAt: twoYears, WatchSeconds: 200},
		{VideoID: ids["fp-two.mp4"], StartedAt: time.Date(2026, 12, 13, 10, 0, 0, 0, time.Local), WatchSeconds: 300}, // 今年：排除
		{VideoID: ids["fp-two.mp4"], StartedAt: time.Date(2025, 12, 12, 10, 0, 0, 0, time.Local), WatchSeconds: 300}, // 不同日：排除
	}
	items, ok := srv.buildOnThisDay(events, now)
	if !ok || len(items) != 2 {
		t.Fatalf("应去重后得到 2 条往年今日，ok=%v len=%d", ok, len(items))
	}
	if items[0].Year != 2025 || items[0].Title != "甲片" {
		t.Errorf("首条应为 2025 年甲片，实际 %+v", items[0])
	}
	if items[1].Year != 2024 || items[1].Title != "乙片" {
		t.Errorf("次条应为 2024 年乙片，实际 %+v", items[1])
	}
}

// TestStatsFootprintSectionsRender 验证有数据时三个新分区渲染条目与锚点。
func TestStatsFootprintSectionsRender(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addFootprintFixture(t, srv)
	reportProgress(t, ts, ids["fp-one.mp4"], 600)

	code, body := getHTML(t, ts, "/stats")
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d", code)
	}
	for _, anchor := range []string{"data-person-top", "data-session-dist", "data-onyear-today"} {
		if !strings.Contains(body, anchor) {
			t.Errorf("缺少分区容器 %q", anchor)
		}
	}
	if !strings.Contains(body, `data-kind="director"`) || !strings.Contains(body, "导演甲") {
		t.Error("应渲染导演 Top 条目")
	}
	if !strings.Contains(body, `data-bucket="lt15"`) {
		t.Error("10 分钟会话应落入 lt15 桶")
	}
	if strings.Contains(body, "data-person-empty") || strings.Contains(body, "data-session-empty") {
		t.Error("有数据时不应渲染人物/会话空态")
	}
}

// TestStatsFootprintEmptyStates 验证无事件时三个分区分别渲染空态。
func TestStatsFootprintEmptyStates(t *testing.T) {
	_, ts, _ := newPersistTestServer(t)

	_, body := getHTML(t, ts, "/stats")
	for _, empty := range []string{"data-person-empty", "data-session-empty", "data-onyear-empty"} {
		if !strings.Contains(body, empty) {
			t.Errorf("无事件时应渲染空态 %q", empty)
		}
	}
	for _, item := range []string{"data-person-item", "data-session-row", "data-onyear-item"} {
		if strings.Contains(body, item) {
			t.Errorf("无事件时不应渲染 %q", item)
		}
	}
}

// TestStatsFootprintDegradedWithoutDB 验证零数据库时三个分区整体不渲染。
func TestStatsFootprintDegradedWithoutDB(t *testing.T) {
	srv, ts := newTestServer(t, "")
	if srv.storeEnabled() {
		t.Fatal("该夹具应为无 DB 形态")
	}

	code, body := getHTML(t, ts, "/stats")
	if code != http.StatusOK {
		t.Fatalf("无 DB 应 200，实际 %d", code)
	}
	for _, banned := range []string{
		"data-person-top", "data-session-dist", "data-onyear-today",
		"data-person-item", "data-session-row", "data-onyear-item",
	} {
		if strings.Contains(body, banned) {
			t.Errorf("无 DB 不应渲染 %q", banned)
		}
	}
	if !strings.Contains(body, "未启用持久化") {
		t.Error("无 DB 应保留持久化空态提示")
	}
}

// TestStatsFootprintKeepsSWVersion 验证仅改模板与 handler，SW 缓存版本维持 v14。
func TestStatsFootprintKeepsSWVersion(t *testing.T) {
	_, ts := newTestServer(t, "")
	resp, err := http.Get(ts.URL + "/sw.js")
	if err != nil {
		t.Fatalf("请求 sw.js 失败: %v", err)
	}
	defer resp.Body.Close()
	if !strings.Contains(readAllString(t, resp.Body), "vw-cache-v14") {
		t.Error("REQ-011 不应新增静态文件，SW 应维持 vw-cache-v14")
	}
}

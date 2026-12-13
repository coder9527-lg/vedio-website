package server

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// addAdvancedFixture 在媒体根写入四部文件名含 adv 的视频，其中三部带 NFO（年份/片长），
// 一部完全不写 NFO（元信息缺失），用于覆盖年份/片长的排除语义。返回 相对路径 → 视频 ID。
func addAdvancedFixture(t *testing.T, srv *Server) map[string]string {
	t.Helper()
	root := srv.library.Root()
	movies := []struct {
		file    string
		title   string
		year    int
		runtime int
	}{
		{"adv-old.mp4", "AlphaOld", 2010, 150},
		{"adv-mid.mp4", "BetaMid", 2018, 95},
		{"adv-new.mp4", "GammaNew", 2024, 25},
		{"adv-nometa.mp4", "", 0, 0}, // 无 NFO：年份/片长条件应排除
	}
	for _, mv := range movies {
		if err := os.WriteFile(filepath.Join(root, mv.file), []byte("fake"), 0o644); err != nil {
			t.Fatalf("写视频失败: %v", err)
		}
		if mv.title == "" {
			continue
		}
		nfo := fmt.Sprintf(`<movie><title>%s</title><year>%d</year><runtime>%d</runtime></movie>`,
			mv.title, mv.year, mv.runtime)
		nfoPath := filepath.Join(root, strings.TrimSuffix(mv.file, ".mp4")+".nfo")
		if err := os.WriteFile(nfoPath, []byte(nfo), 0o644); err != nil {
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
	for _, mv := range movies {
		if ids[mv.file] == "" {
			t.Fatalf("夹具视频 %s 未进入媒体库", mv.file)
		}
	}
	return ids
}

// mustSetRating 写入个人评分，失败即终止用例。
func mustSetRating(t *testing.T, srv *Server, videoID string, stars int) {
	t.Helper()
	if err := srv.store.SetRating(videoID, stars); err != nil {
		t.Fatalf("写入评分失败: %v", err)
	}
}

// mustSetTag 给视频打标签，失败即终止用例。
func mustSetTag(t *testing.T, srv *Server, videoID, name string) {
	t.Helper()
	if _, _, err := srv.store.SetVideoTag(videoID, name); err != nil {
		t.Fatalf("写入标签 %q 失败: %v", name, err)
	}
}

// searchPath 用给定参数拼出 /search 链接（中文标签统一转义）。
func searchPath(params map[string]string) string {
	values := url.Values{}
	for k, v := range params {
		if v != "" {
			values.Set(k, v)
		}
	}
	return "/search?" + values.Encode()
}

// TestSearchAdvancedStarFilter 验证评分下限：只保留评分 >= starFrom 的视频，未评分被排除。
func TestSearchAdvancedStarFilter(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addAdvancedFixture(t, srv)
	mustSetRating(t, srv, ids["adv-old.mp4"], 5)
	mustSetRating(t, srv, ids["adv-mid.mp4"], 3)

	code, body := getHTML(t, ts, searchPath(map[string]string{"q": "adv", "starFrom": "4"}))
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d", code)
	}
	if !strings.Contains(body, "AlphaOld") {
		t.Error("4 星筛选应保留 5 星的 AlphaOld")
	}
	for _, gone := range []string{"BetaMid", "GammaNew"} {
		if strings.Contains(body, gone) {
			t.Errorf("4 星筛选不应保留 %s", gone)
		}
	}
	if !strings.Contains(body, "找到 1 个与「adv」匹配的视频") {
		t.Error("评分筛选后计数应为 1")
	}
}

// TestSearchAdvancedYearRange 验证年份闭区间与单端生效，无元信息的视频被排除。
func TestSearchAdvancedYearRange(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	addAdvancedFixture(t, srv)

	// 区间 2015–2020 只命中 2018 的 BetaMid
	_, body := getHTML(t, ts, searchPath(map[string]string{
		"q": "adv", "yearFrom": "2015", "yearTo": "2020",
	}))
	if !strings.Contains(body, "BetaMid") || strings.Contains(body, "AlphaOld") || strings.Contains(body, "GammaNew") {
		t.Error("年份区间 2015–2020 应只命中 BetaMid")
	}

	// 仅下界 2024 只命中 GammaNew
	_, body = getHTML(t, ts, searchPath(map[string]string{"q": "adv", "yearFrom": "2024"}))
	if !strings.Contains(body, "GammaNew") || strings.Contains(body, "BetaMid") {
		t.Error("yearFrom=2024 应只命中 GammaNew")
	}

	// 无元信息的 adv-nometa 在有年份条件时必须被排除
	if !strings.Contains(body, "找到 1 个与「adv」匹配的视频") {
		t.Error("年份条件应排除无元信息视频，计数为 1")
	}
}

// TestSearchAdvancedRuntimeRange 验证片长闭区间，Runtime<=0 的视频被排除。
func TestSearchAdvancedRuntimeRange(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	addAdvancedFixture(t, srv)

	_, body := getHTML(t, ts, searchPath(map[string]string{
		"q": "adv", "minRuntime": "60", "maxRuntime": "120",
	}))
	if !strings.Contains(body, "BetaMid") {
		t.Error("60–120 分钟应保留 95 分钟的 BetaMid")
	}
	for _, gone := range []string{"AlphaOld", "GammaNew"} {
		if strings.Contains(body, gone) {
			t.Errorf("60–120 分钟不应保留 %s", gone)
		}
	}
}

// TestSearchAdvancedTagsAND 验证多标签为 AND 语义。
func TestSearchAdvancedTagsAND(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addAdvancedFixture(t, srv)
	mustSetTag(t, srv, ids["adv-old.mp4"], "纪录片")
	mustSetTag(t, srv, ids["adv-old.mp4"], "想重看")
	mustSetTag(t, srv, ids["adv-mid.mp4"], "纪录片")

	// 两个标签同时具备 → 只剩 AlphaOld
	_, body := getHTML(t, ts, searchPath(map[string]string{"q": "adv", "tags": "纪录片,想重看"}))
	if !strings.Contains(body, "AlphaOld") || strings.Contains(body, "BetaMid") {
		t.Error("tags 为 AND 语义，应只命中同时具备两个标签的 AlphaOld")
	}

	// 单标签 → 两条都在
	_, body = getHTML(t, ts, searchPath(map[string]string{"q": "adv", "tags": "纪录片"}))
	if !strings.Contains(body, "AlphaOld") || !strings.Contains(body, "BetaMid") {
		t.Error("单标签应同时命中 AlphaOld 与 BetaMid")
	}
}

// TestSearchAdvancedComboKeepsSort 验证多条件 AND 组合且不破坏 sort 语义（此处按名称）。
func TestSearchAdvancedComboKeepsSort(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addAdvancedFixture(t, srv)
	mustSetRating(t, srv, ids["adv-old.mp4"], 5)
	mustSetRating(t, srv, ids["adv-mid.mp4"], 3)

	_, body := getHTML(t, ts, searchPath(map[string]string{
		"q": "adv", "sort": "name", "starFrom": "3",
		"yearFrom": "2000", "yearTo": "2030", "minRuntime": "1", "maxRuntime": "200",
	}))
	if !strings.Contains(body, "找到 2 个与「adv」匹配的视频") {
		t.Error("组合条件应只剩 AlphaOld 与 BetaMid 两条")
	}
	// sort=name 按文件名排序：adv-mid < adv-old，故 BetaMid 在前（后置筛选不改变相对顺序）
	if strings.Index(body, "BetaMid") > strings.Index(body, "AlphaOld") {
		t.Error("组合筛选后仍应按文件名升序排列")
	}
}

// TestSearchAdvancedWithoutKeyword 验证无关键字但有高级条件时也执行全库筛选。
func TestSearchAdvancedWithoutKeyword(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addAdvancedFixture(t, srv)
	mustSetRating(t, srv, ids["adv-old.mp4"], 5)

	code, body := getHTML(t, ts, "/search?starFrom=4")
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d", code)
	}
	if strings.Contains(body, "输入关键字开始搜索") {
		t.Error("存在高级条件时不应显示无关键字引导空态")
	}
	if !strings.Contains(body, "AlphaOld") {
		t.Error("无条件筛选应命中 5 星的 AlphaOld")
	}
	if !strings.Contains(body, `data-advanced-active`) {
		t.Error("高级条件生效时应输出 data-advanced-active 锚点")
	}
	if !strings.Contains(body, "已应用 1 个高级条件") {
		t.Error("应展示生效条件数摘要")
	}
}

// TestSearchAdvancedReversedRanges 验证反向区间自动交换。
func TestSearchAdvancedReversedRanges(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	addAdvancedFixture(t, srv)

	// yearFrom > yearTo 应等价于 2000–2020
	_, body := getHTML(t, ts, searchPath(map[string]string{
		"q": "adv", "yearFrom": "2020", "yearTo": "2000",
	}))
	if !strings.Contains(body, "AlphaOld") || !strings.Contains(body, "BetaMid") || strings.Contains(body, "GammaNew") {
		t.Error("反向年份区间应自动交换为 2000–2020")
	}

	// minRuntime > maxRuntime 应等价于 30–120：只剩 95 分钟的 BetaMid
	_, body = getHTML(t, ts, searchPath(map[string]string{
		"q": "adv", "minRuntime": "120", "maxRuntime": "30",
	}))
	if !strings.Contains(body, "BetaMid") || strings.Contains(body, "AlphaOld") || strings.Contains(body, "GammaNew") {
		t.Error("反向片长区间应自动交换为 30–120，只保留 BetaMid")
	}
}

// TestSearchAdvancedInvalidValuesIgnored 验证非法值一律按不限处理。
func TestSearchAdvancedInvalidValuesIgnored(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	addAdvancedFixture(t, srv)

	_, base := getHTML(t, ts, "/search?q=adv")
	if !strings.Contains(base, "找到 4 个与「adv」匹配的视频") {
		t.Fatalf("基线应命中 4 条，body 片段不含期望计数")
	}

	for _, params := range []map[string]string{
		{"q": "adv", "starFrom": "0"},
		{"q": "adv", "starFrom": "9"},
		{"q": "adv", "starFrom": "abc"},
		{"q": "adv", "yearFrom": "1899"},
		{"q": "adv", "yearTo": "2101"},
		{"q": "adv", "minRuntime": "-5"},
	} {
		_, body := getHTML(t, ts, searchPath(params))
		if !strings.Contains(body, "找到 4 个与「adv」匹配的视频") {
			t.Errorf("非法参数 %v 应按不限处理，结果仍为 4 条", params)
		}
	}
}

// TestSearchAdvancedUnknownTagEmpty 验证不存在的标签导致零结果而非静默回退全量。
func TestSearchAdvancedUnknownTagEmpty(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	addAdvancedFixture(t, srv)

	_, body := getHTML(t, ts, searchPath(map[string]string{"q": "adv", "tags": "幽灵标签"}))
	if !strings.Contains(body, "data-search-empty") {
		t.Error("标签不存在应渲染 data-search-empty 空态")
	}
	if strings.Contains(body, "video-card") {
		t.Error("标签不存在不应渲染任何卡片")
	}
}

// TestSearchAdvancedTagLimit 验证多标签最多取前 5 个参与 AND。
func TestSearchAdvancedTagLimit(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addAdvancedFixture(t, srv)
	for _, name := range []string{"t1", "t2", "t3", "t4", "t5"} {
		mustSetTag(t, srv, ids["adv-old.mp4"], name)
	}
	mustSetTag(t, srv, ids["adv-mid.mp4"], "t6")

	// 6 个标签里只有前 5 个生效：AlphaOld 命中，BetaMid 的 t6 被截断
	_, body := getHTML(t, ts, searchPath(map[string]string{
		"q": "adv", "tags": "t1,t2,t3,t4,t5,t6",
	}))
	if !strings.Contains(body, "AlphaOld") {
		t.Error("前 5 个标签应命中 AlphaOld")
	}
	if strings.Contains(body, "BetaMid") {
		t.Error("第 6 个标签应被截断，BetaMid 不应命中")
	}
}

// TestSearchAdvancedTagsOverrideSingleTag 验证 tags 非空时忽略单个 tag。
func TestSearchAdvancedTagsOverrideSingleTag(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addAdvancedFixture(t, srv)
	mustSetTag(t, srv, ids["adv-old.mp4"], "纪录片")
	mustSetTag(t, srv, ids["adv-old.mp4"], "想重看")
	mustSetTag(t, srv, ids["adv-mid.mp4"], "纪录片")

	_, body := getHTML(t, ts, searchPath(map[string]string{
		"q": "adv", "tag": "纪录片", "tags": "想重看",
	}))
	if !strings.Contains(body, "AlphaOld") {
		t.Error("tags 生效时应保留 AlphaOld")
	}
	if strings.Contains(body, "BetaMid") {
		t.Error("tags 应优先于单个 tag，BetaMid（只有纪录片）不应命中")
	}
}

// TestSearchAdvancedStoreDisabled 验证无持久化时评分与标签控件隐藏、参数按不限忽略。
func TestSearchAdvancedStoreDisabled(t *testing.T) {
	srv, ts := newTestServer(t, "")
	if srv.storeEnabled() {
		t.Fatal("该夹具应为无 DB 形态")
	}

	code, body := getHTML(t, ts, "/search?q=adv&starFrom=4&tags=纪录片")
	if code != http.StatusOK {
		t.Fatalf("无 DB 搜索页应 200，实际 %d", code)
	}
	if strings.Contains(body, `data-filter="stars"`) {
		t.Error("无 DB 时不应渲染评分筛选控件")
	}
	if strings.Contains(body, `data-filter="tags"`) {
		t.Error("无 DB 时不应渲染标签组合控件")
	}
	// 年份/片长只依赖内存元数据，仍应渲染
	if !strings.Contains(body, `data-filter="year"`) || !strings.Contains(body, `data-filter="runtime"`) {
		t.Error("无 DB 时年份与片长筛选仍应可用")
	}
}

// TestSearchAdvancedKeepsSWVersion 验证仅改 handler 与模板，SW 缓存版本维持 v14。
func TestSearchAdvancedKeepsSWVersion(t *testing.T) {
	_, ts := newTestServer(t, "")
	resp, err := http.Get(ts.URL + "/sw.js")
	if err != nil {
		t.Fatalf("请求 sw.js 失败: %v", err)
	}
	defer resp.Body.Close()
	if !strings.Contains(readAllString(t, resp.Body), "vw-cache-v14") {
		t.Error("REQ-009 不应新增静态文件，SW 应维持 vw-cache-v14")
	}
}

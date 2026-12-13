package server

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// addStorageDimFixture 写入带年份/类型 NFO 的视频与多级目录，供年份/类型/目录维度断言。
func addStorageDimFixture(t *testing.T, srv *Server) {
	t.Helper()
	root := srv.library.Root()
	items := []struct {
		rel  string
		size int
		nfo  string
	}{
		{"meta/2010-a.mp4", 100, `<movie><title>A</title><year>2010</year><genre>科幻</genre></movie>`},
		{"meta/2010-b.mp4", 200, `<movie><title>B</title><year>2010</year><genre>科幻</genre><genre>冒险</genre></movie>`},
		{"meta/2024-c.mp4", 50, `<movie><title>C</title><year>2024</year><genre>纪录片</genre></movie>`},
		{"meta/nometa.mp4", 10, ""}, // 无元信息：年份=未知、类型=未分类
		{"shows/A/Season 01/ep1.mp4", 300, ""},
		{"shows/B/b1.mp4", 20, ""},
	}
	for _, it := range items {
		p := filepath.Join(root, it.rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("创建目录失败: %v", err)
		}
		if err := os.WriteFile(p, bytes.Repeat([]byte("x"), it.size), 0o644); err != nil {
			t.Fatalf("写入测试文件失败: %v", err)
		}
		if it.nfo != "" {
			nfoPath := strings.TrimSuffix(p, ".mp4") + ".nfo"
			if err := os.WriteFile(nfoPath, []byte(it.nfo), 0o644); err != nil {
				t.Fatalf("写入 NFO 失败: %v", err)
			}
		}
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatalf("重扫失败: %v", err)
	}
}

// TestStorageYearAndGenreDims 验证按年份/主类型聚合、排序与未知归桶置末。
func TestStorageYearAndGenreDims(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	addStorageDimFixture(t, srv)

	code, body := getHTML(t, ts, "/library/storage")
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d", code)
	}
	for _, anchor := range []string{"data-storage-years", "data-storage-genres"} {
		if !strings.Contains(body, anchor) {
			t.Errorf("缺少分区容器 %q", anchor)
		}
	}

	// 年份：2010（300 字节）> 2024（50 字节）> 未知（置末）
	y2010, y2024, yUnknown := strings.Index(body, `data-year="2010"`), strings.Index(body, `data-year="2024"`), strings.Index(body, `data-year="未知"`)
	if y2010 < 0 || y2024 < 0 || yUnknown < 0 {
		t.Fatalf("年份锚点缺失: 2010=%d 2024=%d 未知=%d", y2010, y2024, yUnknown)
	}
	if !(y2010 < y2024 && y2024 < yUnknown) {
		t.Error("年份应按占用降序且「未知」置末")
	}

	// 类型：科幻(300) 在纪录片(50) 前，「未分类」置末；多类型只取主类型
	gSci, gDoc, gNone := strings.Index(body, `data-genre="科幻"`), strings.Index(body, `data-genre="纪录片"`), strings.Index(body, `data-genre="未分类"`)
	if gSci < 0 || gDoc < 0 || gNone < 0 {
		t.Fatalf("类型锚点缺失: 科幻=%d 纪录片=%d 未分类=%d", gSci, gDoc, gNone)
	}
	if !(gSci < gDoc && gDoc < gNone) {
		t.Error("类型应按占用降序且「未分类」置末")
	}
	if strings.Contains(body, `data-genre="冒险"`) {
		t.Error("多类型视频应只计入第一个主类型，不应出现「冒险」桶")
	}
}

// TestStorageDeepDirDims 验证目录维度按完整父路径聚合，不再合并到一级目录。
func TestStorageDeepDirDims(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	addStorageDimFixture(t, srv)

	_, body := getHTML(t, ts, "/library/storage")
	season := strings.Index(body, `data-dir="shows/A/Season 01"`)
	bDir := strings.Index(body, `data-dir="shows/B"`)
	if season < 0 || bDir < 0 {
		t.Fatalf("目录维度锚点缺失: Season01=%d showsB=%d", season, bDir)
	}
	if strings.Contains(body, `data-dir="shows"`) {
		t.Error("目录维度应按完整父路径聚合，不应退化成一级目录 shows")
	}
	if season > bDir {
		t.Error("Season 01（300 字节）应排在 shows/B（20 字节）之前")
	}
	if !strings.Contains(body, `data-dir="根目录"`) {
		t.Error("媒体根目录散文件应归入「根目录」桶")
	}
}

// TestStorageDimsEmptyLibrary 验证空库时沿用页面级空态，三个新分区不渲染（与既有行为一致）。
func TestStorageDimsEmptyLibrary(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	if err := os.Remove(filepath.Join(srv.library.Root(), "movie.mp4")); err != nil {
		t.Fatalf("删除夹具视频失败: %v", err)
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatalf("重扫失败: %v", err)
	}

	code, body := getHTML(t, ts, "/library/storage")
	if code != http.StatusOK {
		t.Fatalf("空库应 200，实际 %d", code)
	}
	if !strings.Contains(body, "媒体库中还没有可分析的视频文件") {
		t.Error("空库应渲染既有的页面级空态")
	}
	for _, banned := range []string{
		"data-storage-years", "data-storage-genres", "data-storage-deepdirs",
		"data-year-row", "data-genre-row", "data-dir-row",
	} {
		if strings.Contains(body, banned) {
			t.Errorf("空库不应渲染 %q", banned)
		}
	}
}

// TestStorageDimsLimit 验证年份桶最多 10 个已知年份，「未知」不占名额。
func TestStorageDimsLimit(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t) // 自带 movie.mp4（无元信息 → 未知）
	root := srv.library.Root()
	for i := 0; i < 12; i++ {
		year := 2000 + i
		base := filepath.Join(root, "years", fmt.Sprintf("y%d", year))
		if err := os.MkdirAll(base, 0o755); err != nil {
			t.Fatalf("创建目录失败: %v", err)
		}
		mp4 := filepath.Join(base, fmt.Sprintf("y%d.mp4", year))
		if err := os.WriteFile(mp4, bytes.Repeat([]byte("x"), 10+i), 0o644); err != nil {
			t.Fatalf("写视频失败: %v", err)
		}
		nfo := fmt.Sprintf(`<movie><title>Y%d</title><year>%d</year></movie>`, year, year)
		if err := os.WriteFile(filepath.Join(base, fmt.Sprintf("y%d.nfo", year)), []byte(nfo), 0o644); err != nil {
			t.Fatalf("写 NFO 失败: %v", err)
		}
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatalf("重扫失败: %v", err)
	}

	_, body := getHTML(t, ts, "/library/storage")
	// 10 个已知年份 + 1 个「未知」
	if got := strings.Count(body, "data-year-row"); got != 11 {
		t.Errorf("年份行数期望 11（10 已知 + 未知），实际 %d", got)
	}
	if !strings.Contains(body, `data-year="未知"`) {
		t.Error("「未知」桶应保留且不占 10 个名额")
	}
}

// TestStorageDimsWithoutStore 验证零数据库（store=nil）时新分区照常可用。
func TestStorageDimsWithoutStore(t *testing.T) {
	ts, _, _ := newSubtitleUploadServer(t)

	code, body := getHTML(t, ts, "/library/storage")
	if code != http.StatusOK {
		t.Fatalf("无 DB 应 200，实际 %d", code)
	}
	if !strings.Contains(body, "data-storage-years") {
		t.Error("无 DB 时按年份分区仍应渲染（纯内存聚合）")
	}
	if !strings.Contains(body, `data-year="未知"`) {
		t.Error("夹具无元信息，应出现「未知」年份桶")
	}
	if !strings.Contains(body, `data-genre="未分类"`) {
		t.Error("夹具无元信息，应出现「未分类」类型桶")
	}
}

// TestStorageDimsKeepsSWVersion 验证未新增静态文件，SW 缓存版本维持 v14。
func TestStorageDimsKeepsSWVersion(t *testing.T) {
	_, ts, _ := newPersistTestServer(t)
	resp, err := http.Get(ts.URL + "/sw.js")
	if err != nil {
		t.Fatalf("请求 sw.js 失败: %v", err)
	}
	defer resp.Body.Close()
	if !strings.Contains(readAllString(t, resp.Body), "vw-cache-v14") {
		t.Error("REQ-012 不应新增静态文件，SW 应维持 vw-cache-v14")
	}
}

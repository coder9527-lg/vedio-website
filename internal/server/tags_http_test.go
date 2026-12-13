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

// addTagFixture 在媒体根写入 n 部 tag-vN.mp4 并重扫，返回 相对路径 → 视频 ID。
func addTagFixture(t *testing.T, srv *Server, n int) map[string]string {
	t.Helper()
	root := srv.library.Root()
	for i := 1; i <= n; i++ {
		name := fmt.Sprintf("tag-v%d.mp4", i)
		if err := os.WriteFile(filepath.Join(root, name), []byte("fake"), 0o644); err != nil {
			t.Fatalf("写视频失败: %v", err)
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

// TestTagsPageRendersCloud 验证标签云的排序、计数与字号三档。
func TestTagsPageRendersCloud(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addTagFixture(t, srv, 6)

	// 6 部打「多」、前 3 部打「中」、第 1 部打「少」
	for i := 1; i <= 6; i++ {
		mustSetTag(t, srv, ids[fmt.Sprintf("tag-v%d.mp4", i)], "多")
	}
	for i := 1; i <= 3; i++ {
		mustSetTag(t, srv, ids[fmt.Sprintf("tag-v%d.mp4", i)], "中")
	}
	mustSetTag(t, srv, ids["tag-v1.mp4"], "少")

	code, body := getHTML(t, ts, "/tags")
	if code != http.StatusOK {
		t.Fatalf("标签页应 200，实际 %d", code)
	}
	if !strings.Contains(body, "data-tags-cloud") {
		t.Error("有标签时应渲染 data-tags-cloud")
	}
	if got := strings.Count(body, "data-tag-item"); got != 3 {
		t.Errorf("应有 3 个标签项，实际 %d", got)
	}
	// 计数与字号档位
	for _, want := range []string{`data-count="6" data-size="lg"`, `data-count="3" data-size="md"`, `data-count="1" data-size="sm"`} {
		if !strings.Contains(body, want) {
			t.Errorf("缺少期望的标签属性 %s", want)
		}
	}
	// 计数降序：多 → 中 → 少
	if strings.Index(body, "多") > strings.Index(body, "中") || strings.Index(body, "中") > strings.Index(body, "少") {
		t.Error("标签应按计数降序排列")
	}
	if strings.Contains(body, "data-tags-empty") {
		t.Error("有标签时不应渲染空态")
	}
}

// TestTagsPageCountMatchesResultPage 验证标签计数与点击后结果页条数一致。
func TestTagsPageCountMatchesResultPage(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addTagFixture(t, srv, 4)
	for i := 1; i <= 3; i++ {
		mustSetTag(t, srv, ids[fmt.Sprintf("tag-v%d.mp4", i)], "科幻")
	}

	_, body := getHTML(t, ts, "/tags")
	if !strings.Contains(body, `data-count="3"`) {
		t.Error("「科幻」应有 3 部在库视频")
	}

	_, page := getHTML(t, ts, "/smart/tag?name="+url.QueryEscape("科幻"))
	if !strings.Contains(page, "tag-v1") || !strings.Contains(page, "tag-v2") || !strings.Contains(page, "tag-v3") {
		t.Error("结果页应包含全部 3 部已打标签的视频")
	}
	if strings.Contains(page, "tag-v4") {
		t.Error("未打标签的 tag-v4 不应出现在结果页")
	}
}

// TestTagsPageEmptyState 验证无标签时的引导空态。
func TestTagsPageEmptyState(t *testing.T) {
	_, ts, _ := newPersistTestServer(t)

	code, body := getHTML(t, ts, "/tags")
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d", code)
	}
	if !strings.Contains(body, "data-tags-empty") {
		t.Error("无标签时应渲染 data-tags-empty")
	}
	if strings.Contains(body, "data-tag-item") {
		t.Error("无标签时不应渲染标签项")
	}
}

// TestTagsPageZeroCountTag 验证悬空关联（视频已不在库）的标签仍展示但计数为 0。
func TestTagsPageZeroCountTag(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	mustSetTag(t, srv, "ghost-video", "孤儿标签")

	code, body := getHTML(t, ts, "/tags")
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d", code)
	}
	if !strings.Contains(body, "孤儿标签") {
		t.Error("0 计数标签仍应展示")
	}
	if !strings.Contains(body, `data-count="0" data-size="sm"`) {
		t.Error("0 计数标签应为 sm 档且计数为 0")
	}
}

// TestTagsPageSpecialChars 验证含空格与 & 的标签名完成 URL 转义且页面正常。
func TestTagsPageSpecialChars(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addTagFixture(t, srv, 1)
	mustSetTag(t, srv, ids["tag-v1.mp4"], "科幻 & 太空")

	code, body := getHTML(t, ts, "/tags")
	if code != http.StatusOK {
		t.Fatalf("应 200，实际 %d", code)
	}
	if !strings.Contains(body, "科幻") {
		t.Error("应展示标签名")
	}
	if !strings.Contains(body, "%26") {
		t.Error("& 应被 URL 转义为 %26")
	}
}

// TestTagsNavEntryOnHome 验证首页导航下拉出现标签入口。
func TestTagsNavEntryOnHome(t *testing.T) {
	_, ts, _ := newPersistTestServer(t)

	_, body := getHTML(t, ts, "/")
	if !strings.Contains(body, `href="/tags"`) {
		t.Error("首页应提供 /tags 入口")
	}
}

// TestTagsPageStoreDisabled 验证零数据库时渲染空态且不出现标签云锚点。
func TestTagsPageStoreDisabled(t *testing.T) {
	srv, ts := newTestServer(t, "")
	if srv.storeEnabled() {
		t.Fatal("该夹具应为无 DB 形态")
	}

	code, body := getHTML(t, ts, "/tags")
	if code != http.StatusOK {
		t.Fatalf("无 DB 应 200，实际 %d", code)
	}
	if !strings.Contains(body, "未启用持久化") {
		t.Error("无 DB 应展示持久化空态提示")
	}
	for _, banned := range []string{"data-tags-page", "data-tags-cloud", "data-tag-item"} {
		if strings.Contains(body, banned) {
			t.Errorf("无 DB 不应渲染 %q", banned)
		}
	}
}

// TestTagsPageUnauthenticatedRedirect 验证未登录访问 /tags 返回 303。
func TestTagsPageUnauthenticatedRedirect(t *testing.T) {
	_, ts := newTestServer(t, "secret")
	if code, _ := getHTML(t, ts, "/tags"); code != http.StatusSeeOther {
		t.Fatalf("未登录期望 303，实际 %d", code)
	}
}

// TestTagsPageKeepsSWVersion 验证未新增静态文件，SW 缓存版本维持 v14。
func TestTagsPageKeepsSWVersion(t *testing.T) {
	_, ts := newTestServer(t, "")
	resp, err := http.Get(ts.URL + "/sw.js")
	if err != nil {
		t.Fatalf("请求 sw.js 失败: %v", err)
	}
	defer resp.Body.Close()
	if !strings.Contains(readAllString(t, resp.Body), "vw-cache-v14") {
		t.Error("REQ-010 不应新增静态文件，SW 应维持 vw-cache-v14")
	}
}

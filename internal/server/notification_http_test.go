package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/media"
)

// newNoStoreVideoServer 构造零持久化（store=nil）但含一个视频文件的服务，
// 用于验证无 DB 降级：新片分区来自纯文件系统，追剧/续播不渲染。
func newNoStoreVideoServer(t *testing.T, recent bool) (*Server, *httptest.Server) {
	t.Helper()
	root := t.TempDir()
	videoPath := filepath.Join(root, "movie.mp4")
	if err := os.WriteFile(videoPath, []byte("fake-video"), 0o644); err != nil {
		t.Fatalf("写入测试视频失败: %v", err)
	}
	if !recent {
		// 回退到新片窗口（30 天）之外，使其不计入新片通知
		old := time.Now().Add(-(newArrivalWindow + 24*time.Hour))
		if err := os.Chtimes(videoPath, old, old); err != nil {
			t.Fatalf("修改文件时间失败: %v", err)
		}
	}
	lib := media.NewLibrary(root, media.DefaultExts)
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	thumbs, err := media.NewThumbnailer(t.TempDir(), "ffmpeg")
	if err != nil {
		t.Fatalf("NewThumbnailer 失败: %v", err)
	}
	srv, err := New(lib, thumbs, nil, nil, nil, nil, false)
	if err != nil {
		t.Fatalf("New 失败: %v", err)
	}
	ts := newHTTPTestServer(t, srv.Handler())
	return srv, ts
}

// TestNotificationFullThreeSections 三分区全量渲染与只读 JSON 结构、稳定 ID、跳转链接。
func TestNotificationFullThreeSections(t *testing.T) {
	srv, ts, root, showID := newSubShowServer(t)

	// 追剧：先订阅，再新增 E3 并设未来 ModTime，制造 NewCount=1
	if _, body := doJSON(t, ts, http.MethodPost, "/api/v1/shows/"+showID+"/subscribe", nil); body["subscribed"] != true {
		t.Fatal("订阅失败")
	}
	e3 := filepath.Join(root, "剧A", "剧A.S01E03.mkv")
	if err := os.WriteFile(e3, []byte("d"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(e3, future, future); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatalf("重扫失败: %v", err)
	}

	// 续播：对剧内任一视频上报「看到一半」进度（>5s 且 <95%）
	videoIDs := srv.library.ShowVideos(showID)
	var epID string
	for id := range videoIDs {
		epID = id
		break
	}
	if code, _ := doJSON(t, ts, http.MethodPut, "/api/v1/videos/"+epID+"/progress",
		map[string]any{"position": 30, "duration": 120}); code != http.StatusOK {
		t.Fatalf("上报续播进度应 200，实际 %d", code)
	}

	// SSR 页面：三分区锚点、稳定 ID、本地已读键与全部已读按钮
	code, html := getHTML(t, ts, "/notifications")
	if code != http.StatusOK {
		t.Fatalf("通知中心页应 200，实际 %d", code)
	}
	for _, want := range []string{
		`data-notif-section="new"`,
		`data-notif-section="show"`,
		`data-notif-section="continue"`,
		"通知中心",
		"vw:notif-read",
		`data-notif-mark-all`,
		`data-notif-id="new:`,
		`data-notif-id="show:`,
		`data-notif-id="continue:`,
		`href="/watch/`,
		`href="/shows/`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("通知页缺少锚点 %q", want)
		}
	}

	// 只读 JSON：三分区键、稳定 ID 前缀与 total 汇总
	apiCode, body := doJSON(t, ts, http.MethodGet, "/api/v1/notifications", nil)
	if apiCode != http.StatusOK {
		t.Fatalf("通知 JSON 应 200，实际 %d", apiCode)
	}
	newItems, _ := body["newArrivals"].([]any)
	showItems, _ := body["showUpdates"].([]any)
	contItems, _ := body["continue"].([]any)
	if len(newItems) == 0 || len(showItems) != 1 || len(contItems) != 1 {
		t.Fatalf("三分区条数不符 new=%d show=%d cont=%d body=%v",
			len(newItems), len(showItems), len(contItems), body)
	}
	if id, _ := showItems[0].(map[string]any)["id"].(string); id != "show:"+showID {
		t.Fatalf("追剧通知稳定 ID 应为 show:%s，实际 %v", showID, showItems[0])
	}
	if id, _ := contItems[0].(map[string]any)["id"].(string); id != "continue:"+epID {
		t.Fatalf("续播通知稳定 ID 应为 continue:%s，实际 %v", epID, contItems[0])
	}
	if total, _ := body["total"].(float64); int(total) != len(newItems)+len(showItems)+len(contItems) {
		t.Fatalf("total 与三分区合计不符 body=%v", body)
	}
}

// TestNotificationEmptyState 全部为空时渲染统一空态，且不出现任何通知条目。
func TestNotificationEmptyState(t *testing.T) {
	// 唯一视频在新片窗口之外，无订阅、无进度 → 三分区全空
	_, ts := newNoStoreVideoServer(t, false)
	code, html := getHTML(t, ts, "/notifications")
	if code != http.StatusOK {
		t.Fatalf("空态页应 200，实际 %d", code)
	}
	if !strings.Contains(html, `data-notif-empty`) {
		t.Fatal("全空时应渲染 data-notif-empty 空态")
	}
	// 真实条目元素带 data-notif-id，内联 JS 选择器不含该属性，可精确判定无条目
	if strings.Contains(html, `data-notif-id=`) {
		t.Fatal("全空时不应渲染任何通知条目")
	}
	// 全部已读按钮元素带 data-notif-mark-all 属性（JS 中只通过选择器引用，不出现该属性字面量）
	if strings.Contains(html, `<button type="button" class="btn-secondary" data-notif-mark-all>`) {
		t.Fatal("全空时不应渲染全部标记已读按钮")
	}
}

// TestNotificationNoStoreDegradation 无 DB：页面 200 仅新片分区，API 503，导航入口隐藏。
func TestNotificationNoStoreDegradation(t *testing.T) {
	_, ts := newNoStoreVideoServer(t, true)

	code, html := getHTML(t, ts, "/notifications")
	if code != http.StatusOK {
		t.Fatalf("无 DB 通知页仍应 200，实际 %d", code)
	}
	if !strings.Contains(html, `data-notif-section="new"`) {
		t.Fatal("无 DB 应仅渲染新片入库分区")
	}
	if strings.Contains(html, `data-notif-section="show"`) || strings.Contains(html, `data-notif-section="continue"`) {
		t.Fatal("无 DB 不应渲染追剧/续播分区")
	}
	if !strings.Contains(html, "DB_PATH") {
		t.Fatal("无 DB 应展示启用持久化的降级提示")
	}

	// API 经 requireStore 返回 503
	apiCode, body := doJSON(t, ts, http.MethodGet, "/api/v1/notifications", nil)
	if apiCode != http.StatusServiceUnavailable {
		t.Fatalf("无 DB 通知 JSON 应 503，实际 %d", apiCode)
	}
	if _, ok := body["error"]; !ok {
		t.Fatalf("503 应返回 error 字段 body=%v", body)
	}

	// 首页导航入口在 StoreOn=false 时隐藏
	_, home := getHTML(t, ts, "/")
	if strings.Contains(home, `data-notif-entry`) {
		t.Fatal("无 DB 时首页不应出现通知中心入口")
	}
}

// TestNotificationWriteMethodsNotAllowed 只注册 GET，写方法由 Go 1.22 mux 自动回 405。
func TestNotificationWriteMethodsNotAllowed(t *testing.T) {
	_, ts, _ := newPersistTestServer(t)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		code, _ := doJSON(t, ts, method, "/api/v1/notifications", nil)
		if code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/v1/notifications 应 405，实际 %d", method, code)
		}
		// 页面路由同样只读
		req, _ := http.NewRequest(method, ts.URL+"/notifications", nil)
		resp, err := noRedirectClient.Do(req)
		if err != nil {
			t.Fatalf("%s /notifications 请求失败: %v", method, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s /notifications 应 405，实际 %d", method, resp.StatusCode)
		}
	}
}

// TestNotificationAuthGate 开启认证时：页面未登录 302 跳登录、API 未登录 401，登录后可访问。
func TestNotificationAuthGate(t *testing.T) {
	_, ts, _ := newSubShowAuthServer(t)

	page := get(t, ts, "/notifications")
	page.Body.Close()
	if page.StatusCode != http.StatusSeeOther || !strings.HasPrefix(page.Header.Get("Location"), "/login") {
		t.Fatalf("未登录访问通知页应 302 跳登录，实际 %d %s", page.StatusCode, page.Header.Get("Location"))
	}

	api := get(t, ts, "/api/v1/notifications")
	api.Body.Close()
	if api.StatusCode != http.StatusUnauthorized {
		t.Fatalf("未登录访问通知 API 应 401，实际 %d", api.StatusCode)
	}

	// 登录后页面与 API 均放行
	loginResp := login(t, ts, "pass-123", "/notifications")
	loginResp.Body.Close()
	cookie := loginResp.Cookies()[0]
	okPage := get(t, ts, "/notifications", cookie)
	okPage.Body.Close()
	if okPage.StatusCode != http.StatusOK {
		t.Fatalf("登录后通知页应 200，实际 %d", okPage.StatusCode)
	}
	okAPI := get(t, ts, "/api/v1/notifications", cookie)
	okAPI.Body.Close()
	if okAPI.StatusCode != http.StatusOK {
		t.Fatalf("登录后通知 API 应 200，实际 %d", okAPI.StatusCode)
	}
}

// TestNotificationHomeEntry 持久化开启时首页渲染通知入口与内联 ID，关闭时隐藏。
func TestNotificationHomeEntry(t *testing.T) {
	_, tsOn, _ := newPersistTestServer(t)
	_, homeOn := getHTML(t, tsOn, "/")
	if !strings.Contains(homeOn, `data-notif-entry`) {
		t.Fatal("持久化开启时首页应渲染通知中心入口")
	}
	if !strings.Contains(homeOn, `id="home-notif-ids"`) {
		t.Fatal("首页应内联通知 ID JSON 供角标计算")
	}

	_, tsOff := newNoStoreVideoServer(t, true)
	_, homeOff := getHTML(t, tsOff, "/")
	if strings.Contains(homeOff, `data-notif-entry`) || strings.Contains(homeOff, `id="home-notif-ids"`) {
		t.Fatal("持久化关闭时首页不应渲染通知入口与角标数据")
	}
}

// TestNotificationNewArrivalLimit 新片分区受 newArrivalLimit 上限约束，不做分页。
func TestNotificationNewArrivalLimit(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	// 在已有 1 个视频基础上再写入 21 个，合计 22 个新片
	for i := 0; i < 21; i++ {
		p := filepath.Join(srv.library.Root(), "clip-"+itoa(i)+".mp4")
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatalf("重扫失败: %v", err)
	}

	_, body := doJSON(t, ts, http.MethodGet, "/api/v1/notifications", nil)
	newItems, _ := body["newArrivals"].([]any)
	if len(newItems) != newArrivalLimit {
		t.Fatalf("新片分区应被截断为 %d，实际 %d", newArrivalLimit, len(newItems))
	}
	total, _ := body["total"].(float64)
	if int(total) > newArrivalLimit+showUpdateLimit+continueLimit {
		t.Fatalf("通知总条目不应超过 30，实际 %d", int(total))
	}
}

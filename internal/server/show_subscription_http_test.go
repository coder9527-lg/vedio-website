package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/auth"
	"github.com/coder9527-lg/vedio-website/internal/media"
	"github.com/coder9527-lg/vedio-website/internal/store"
)

// newSubShowServer 构造带 SQLite 持久化、含一部两集剧（剧A）的测试服务，返回服务、HTTP 服务、库根目录与剧 ID。
func newSubShowServer(t *testing.T) (*Server, *httptest.Server, string, string) {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"剧A/剧A.S01E01.mkv": "a",
		"剧A/剧A.S01E02.mkv": "b",
	}
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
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
	st, err := store.Open(filepath.Join(t.TempDir(), "sub.db"))
	if err != nil {
		t.Fatalf("打开 store 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv, err := New(lib, thumbs, nil, st, nil, nil, false)
	if err != nil {
		t.Fatalf("New 失败: %v", err)
	}
	shows := lib.ListShows()
	if len(shows) != 1 {
		t.Fatalf("期望 1 部剧，实际 %d", len(shows))
	}
	ts := newHTTPTestServer(t, srv.Handler())
	return srv, ts, root, shows[0].ID
}

// newSubShowAuthServer 在 newSubShowServer 基础上开启访问密码与多用户模式，返回服务、HTTP 服务与剧 ID。
func newSubShowAuthServer(t *testing.T) (*Server, *httptest.Server, string) {
	t.Helper()
	srv, ts, _, showID := newSubShowServer(t)
	authn, err := auth.New("pass-123", "test-secret", time.Hour)
	if err != nil {
		t.Fatalf("创建认证器失败: %v", err)
	}
	srv.authenticator = authn
	return srv, ts, showID
}

// userCookie 为指定用户签发会话 Cookie（依赖已进入多用户模式）。
func userCookie(t *testing.T, srv *Server, u *store.User) *http.Cookie {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	srv.issueUserCookie(t, req, w, auth.Claims{
		UserID: u.ID, Role: u.Role, TokenVersion: u.TokenVersion,
	})
	return w.Result().Cookies()[0]
}

// TestShowSubscribeLifecycle 订阅/重复幂等/状态查询/取消的完整链路。
func TestShowSubscribeLifecycle(t *testing.T) {
	_, ts, _, showID := newSubShowServer(t)

	// 初始未订阅
	code, body := doJSON(t, ts, http.MethodGet, "/api/v1/shows/"+showID+"/subscribe", nil)
	if code != http.StatusOK || body["subscribed"] != false {
		t.Fatalf("初始订阅状态应为 false，code=%d body=%v", code, body)
	}

	// 订阅
	code, body = doJSON(t, ts, http.MethodPost, "/api/v1/shows/"+showID+"/subscribe", nil)
	if code != http.StatusOK || body["subscribed"] != true {
		t.Fatalf("订阅应 200 且 subscribed=true，code=%d body=%v", code, body)
	}
	// 重复订阅幂等
	if code, body = doJSON(t, ts, http.MethodPost, "/api/v1/shows/"+showID+"/subscribe", nil); code != http.StatusOK {
		t.Fatalf("重复订阅应幂等 200，实际 %d", code)
	}
	// 状态查询为 true
	if code, body = doJSON(t, ts, http.MethodGet, "/api/v1/shows/"+showID+"/subscribe", nil); code != http.StatusOK || body["subscribed"] != true {
		t.Fatalf("订阅后状态应为 true，code=%d body=%v", code, body)
	}

	// 追剧页与清单接口包含该剧
	if c, html := getHTML(t, ts, "/my-shows"); c != http.StatusOK || !strings.Contains(html, "剧A") {
		t.Fatalf("追剧页应含剧名，code=%d", c)
	}
	code, body = doJSON(t, ts, http.MethodGet, "/api/v1/show-subscriptions", nil)
	if code != http.StatusOK || body["count"] != float64(1) {
		t.Fatalf("清单应有 1 条，code=%d body=%v", code, body)
	}

	// 取消
	code, body = doJSON(t, ts, http.MethodDelete, "/api/v1/shows/"+showID+"/subscribe", nil)
	if code != http.StatusOK || body["subscribed"] != false {
		t.Fatalf("取消应 200 且 subscribed=false，code=%d body=%v", code, body)
	}
	if code, body = doJSON(t, ts, http.MethodGet, "/api/v1/show-subscriptions", nil); code != http.StatusOK || body["count"] != float64(0) {
		t.Fatalf("取消后清单应为空，code=%d body=%v", code, body)
	}
}

// TestShowSubscribeNewEpisodeCount 核心更新判定：订阅后新增一集，新集计数应为 1。
func TestShowSubscribeNewEpisodeCount(t *testing.T) {
	srv, ts, root, showID := newSubShowServer(t)

	if _, body := doJSON(t, ts, http.MethodPost, "/api/v1/shows/"+showID+"/subscribe", nil); body["subscribed"] != true {
		t.Fatal("订阅失败")
	}
	// 订阅当下无更新
	_, body := doJSON(t, ts, http.MethodGet, "/api/v1/show-subscriptions", nil)
	if first := firstShowNewCount(t, body); first != 0 {
		t.Fatalf("订阅当下新集数应为 0，实际 %d", first)
	}

	// 新增 E3，并把 ModTime 设为未来（确保晚于订阅基线），重新扫描入库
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

	_, body = doJSON(t, ts, http.MethodGet, "/api/v1/show-subscriptions", nil)
	if got := firstShowNewCount(t, body); got != 1 {
		t.Fatalf("新增一集后新集数应为 1，实际 %d body=%v", got, body)
	}
}

// TestShowSubscribe404 对不存在的剧集 ID 调用三个接口均应 404。
func TestShowSubscribe404(t *testing.T) {
	_, ts, _, _ := newSubShowServer(t)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/shows/nope/subscribe"},
		{http.MethodDelete, "/api/v1/shows/nope/subscribe"},
		{http.MethodGet, "/api/v1/shows/nope/subscribe"},
	} {
		code, body := doJSON(t, ts, c.method, c.path, nil)
		if code != http.StatusNotFound || body["error"] != "show not found" {
			t.Fatalf("%s 不存在剧集应 404 show not found，code=%d body=%v", c.method, code, body)
		}
	}
}

// TestShowSubscribeNoStore 未启用持久化时 API 503、追剧页 302 回首页。
func TestShowSubscribeNoStore(t *testing.T) {
	_, tsNoStore := newTestServer(t, "")
	code, _ := doJSON(t, tsNoStore, http.MethodGet, "/api/v1/show-subscriptions", nil)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("无 DB 清单接口应 503，实际 %d", code)
	}
	code, _ = doJSON(t, tsNoStore, http.MethodPost, "/api/v1/shows/whatever/subscribe", nil)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("无 DB 订阅接口应 503，实际 %d", code)
	}
	// 追剧页 SSR 302
	resp := get(t, tsNoStore, "/my-shows")
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("无 DB 追剧页应 302，实际 %d", resp.StatusCode)
	}
}

// TestShowSubscribeOrphanCleanup 剧集目录删除后，悬空订阅应在访问清单时惰性清理。
func TestShowSubscribeOrphanCleanup(t *testing.T) {
	srv, ts, root, showID := newSubShowServer(t)
	if _, body := doJSON(t, ts, http.MethodPost, "/api/v1/shows/"+showID+"/subscribe", nil); body["subscribed"] != true {
		t.Fatal("订阅失败")
	}
	// 删除整个剧集目录并重扫，该剧从内存索引消失
	if err := os.RemoveAll(filepath.Join(root, "剧A")); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatalf("重扫失败: %v", err)
	}
	code, body := doJSON(t, ts, http.MethodGet, "/api/v1/show-subscriptions", nil)
	if code != http.StatusOK || body["count"] != float64(0) {
		t.Fatalf("悬空订阅清理后清单应为空，code=%d body=%v", code, body)
	}
	if subs, err := srv.store.ListShowSubscriptions(); err != nil || len(subs) != 0 {
		t.Fatalf("悬空订阅行应已清理，subs=%v err=%v", subs, err)
	}
}

// TestMyShowsEmptyState 空订阅时追剧页 200 且展示空态文案。
func TestMyShowsEmptyState(t *testing.T) {
	_, ts, _, _ := newSubShowServer(t)
	code, html := getHTML(t, ts, "/my-shows")
	if code != http.StatusOK {
		t.Fatalf("空追剧页应 200，实际 %d", code)
	}
	if !strings.Contains(html, "还没有追剧") {
		t.Error("空追剧页应展示空态文案")
	}
}

// TestShowSubscribeAuthEnforcement 开启认证后：未登录写操作 401、追剧页 302；viewer 凭 personal.rating 可订阅。
func TestShowSubscribeAuthEnforcement(t *testing.T) {
	srv, ts, showID := newSubShowAuthServer(t)
	viewer, err := srv.store.CreateUser("bob", "观看者", "pw", store.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	srv.refreshMultiUser()

	// 未登录：订阅写操作 401
	if code, _ := doJSON(t, ts, http.MethodPost, "/api/v1/shows/"+showID+"/subscribe", nil); code != http.StatusUnauthorized {
		t.Fatalf("未登录订阅应 401，实际 %d", code)
	}
	// 未登录：追剧页 302 跳登录
	resp := get(t, ts, "/my-shows")
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Fatalf("未登录追剧页应 302 跳登录，实际 %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// viewer 携带会话后可订阅（personal.rating 权限）
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/shows/"+showID+"/subscribe", nil)
	req.AddCookie(userCookie(t, srv, viewer))
	okResp, err := noRedirectClient.Do(req)
	if err != nil {
		t.Fatalf("viewer 订阅请求失败: %v", err)
	}
	okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("viewer 应可订阅（personal.rating），实际 %d", okResp.StatusCode)
	}
	subscribed, err := srv.store.IsShowSubscribed(showID)
	if err != nil {
		t.Fatal(err)
	}
	if !subscribed {
		t.Fatal("viewer 订阅后订阅表应存在该行")
	}
}

// firstShowNewCount 从清单响应中取第一部剧的 newCount。
func firstShowNewCount(t *testing.T, body map[string]any) int {
	t.Helper()
	shows, ok := body["shows"].([]any)
	if !ok || len(shows) == 0 {
		return 0
	}
	first, ok := shows[0].(map[string]any)
	if !ok {
		t.Fatalf("清单条目结构异常: %v", shows[0])
	}
	n, _ := first["NewCount"].(float64)
	return int(n)
}

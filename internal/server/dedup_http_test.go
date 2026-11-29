package server

import (
	"encoding/json"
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

// dedupURL 是片库检测接口的固定路径。
const dedupURL = "/api/v1/library/dedup"

// getDedupStatus 请求 GET 状态接口并解析 JSON。
func getDedupStatus(t *testing.T, base string) (int, map[string]any) {
	t.Helper()
	resp, err := noRedirectClient.Get(base + dedupURL)
	if err != nil {
		t.Fatalf("GET dedup 失败: %v", err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// postDedup 发起 POST 启动请求并解析 JSON。
func postDedup(t *testing.T, base string) (int, map[string]any) {
	t.Helper()
	resp, err := noRedirectClient.Post(base+dedupURL, "application/json", strings.NewReader(""))
	if err != nil {
		t.Fatalf("POST dedup 失败: %v", err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// pollDedupDone 轮询直到 running=false，返回最终状态。
func pollDedupDone(t *testing.T, base string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, st := getDedupStatus(t, base)
		if code != http.StatusOK {
			t.Fatalf("轮询状态码 = %d", code)
		}
		if running, _ := st["running"].(bool); !running {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("检测任务超时未结束: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// writeDedupFixture 在媒体根目录写入一组异名真重复 + 一个独立文件，重新扫描。
func writeDedupFixture(t *testing.T, srv *Server) {
	t.Helper()
	root := srv.library.Root()
	dup := strings.Repeat("真重复内容块-", 300)
	files := map[string]string{
		"dir-a/收藏版.mp4":  dup,
		"dir-b/改名残留.mkv": dup,
		"dir-c/独立视频.mp4": strings.Repeat("另一段独立内容-", 300),
	}
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("建目录失败: %v", err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("写夹具失败: %v", err)
		}
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatalf("重新扫描失败: %v", err)
	}
}

// TestDedupAPILifecycle 匿名模式：POST 启动 202 + running/total/startedAt，轮询至结束并得到内容级重复组。
func TestDedupAPILifecycle(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	writeDedupFixture(t, srv)

	// 从未触发：GET 返回 running=false 空报告，不报错
	code, before := getDedupStatus(t, ts.URL)
	if code != http.StatusOK {
		t.Fatalf("未触发 GET 状态码 = %d", code)
	}
	if running, _ := before["running"].(bool); running {
		t.Fatal("从未触发时 running 应为 false")
	}
	if groups, ok := before["groups"].([]any); !ok || len(groups) != 0 {
		t.Fatalf("从未触发时 groups 应为空数组，得到 %v", before["groups"])
	}

	code, started := postDedup(t, ts.URL)
	if code != http.StatusAccepted {
		t.Fatalf("POST 启动状态码 = %d，期望 202", code)
	}
	if running, _ := started["running"].(bool); !running {
		t.Error("启动后 running 应为 true")
	}
	if total, _ := started["total"].(float64); total < 3 {
		t.Errorf("total = %v，期望至少 3", started["total"])
	}
	if started["startedAt"] == nil || started["startedAt"] == "" {
		t.Error("启动响应应包含 startedAt")
	}

	final := pollDedupDone(t, ts.URL)
	if final["finishedAt"] == nil || final["finishedAt"] == "" {
		t.Error("结束后应包含 finishedAt")
	}
	groups, _ := final["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("内容级重复组数 = %d，期望 1", len(groups))
	}
	g0 := groups[0].(map[string]any)
	videos, _ := g0["videos"].([]any)
	if len(videos) != 2 {
		t.Fatalf("组成员 = %d，期望 2", len(videos))
	}
	// 可回收空间 = (2-1) × 单文件大小，应大于 0
	if reclaim, _ := g0["reclaim"].(float64); reclaim <= 0 {
		t.Errorf("可回收空间应 > 0，得到 %v", g0["reclaim"])
	}
	// 小文件基线：夹具都远小于 50MiB，应进入低质量清单并带「体积过小」
	lq, _ := final["lowQuality"].([]any)
	if len(lq) == 0 {
		t.Fatal("应至少有体积过小的低质量项")
	}
}

// TestDedupAPIConflict 运行中再次 POST 返回 409，且不启动第二个任务。
func TestDedupAPIConflict(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	// 写入足够多内容，制造一个稳定的运行窗口（同 size 候选需全量哈希）
	root := srv.library.Root()
	big := strings.Repeat("冲突窗口内容-", 20000)
	for _, rel := range []string{"a/x.mp4", "b/y.mp4"} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(big), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatal(err)
	}

	code, _ := postDedup(t, ts.URL)
	if code != http.StatusAccepted {
		t.Fatalf("首次 POST = %d", code)
	}
	// 在任务运行窗口内重试 POST，直到观察到 409（任务很快则循环内最终也会拿到 409/202 之一）
	gotConflict := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c, st := postDedup(t, ts.URL); c == http.StatusConflict {
			gotConflict = true
			if running, _ := st["running"].(bool); !running {
				t.Fatal("409 响应应回传 running=true 的当前进度")
			}
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if !gotConflict {
		t.Fatal("运行窗口内未观察到 409 冲突响应")
	}
	pollDedupDone(t, ts.URL)
}

// TestDedupPageRendersSections 页面渲染两个新区块、关键文案与 data 属性、空态与开始按钮。
func TestDedupPageRendersSections(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	writeDedupFixture(t, srv)

	// 未检测：空态 + 开始按钮，无结果
	code, html := getHTML(t, ts, "/library/storage")
	if code != http.StatusOK {
		t.Fatalf("页面状态码 = %d", code)
	}
	containsAll(t, html,
		`内容级重复检测`,
		`低质量可疑文件`,
		`开始检测`,
		`尚未检测`,
		`data-dedup-has-run="false"`,
		`三级漏斗`,
	)

	// 跑一次检测后刷新页面：结果区块与可回收文案出现
	postDedup(t, ts.URL)
	final := pollDedupDone(t, ts.URL)
	_ = final
	code, html = getHTML(t, ts, "/library/storage")
	if code != http.StatusOK {
		t.Fatalf("检测后页面状态码 = %d", code)
	}
	containsAll(t, html,
		`data-dedup-has-run="true"`,
		`可回收 ≈`,
		`内容级重复组`,
		`体积过小`,
		`/watch/`,
	)
	if strings.Contains(html, `id="dedup-idle" data-testid="dedup-idle"`) {
		// 空态节点仍在 DOM，但应带 hidden；这里确认 has-run 时不是可见空态
		if !strings.Contains(html, `id="dedup-idle" data-testid="dedup-idle" hidden`) {
			t.Error("已检测后空态节点应被 hidden")
		}
	}
}

// TestDedupEmptyLibraryPage 空库页面新区块仍是 200 且显示空态，不出现 Go 零值报错。
func TestDedupEmptyLibraryPage(t *testing.T) {
	_, ts := newTestServer(t, "") // 空媒体目录、匿名模式
	code, html := getHTML(t, ts, "/library/storage")
	if code != http.StatusOK {
		t.Fatalf("空库页面状态码 = %d", code)
	}
	containsAll(t, html, `内容级重复检测`, `开始检测`, `尚未检测`)
}

// TestDedupRBACForbidden 多用户模式：pm/viewer 调用检测接口 403，admin 放行。
func TestDedupRBACForbidden(t *testing.T) {
	srv := newRBACTestServer(t)
	// RBAC 夹具默认无媒体库；admin 放行后 handler 会访问 library，补一个空库避免 nil 解引用
	srv.library = media.NewLibrary(t.TempDir(), media.DefaultExts)
	st := srv.store
	admin, err := st.CreateUser("root", "超管", "pw", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	pm, err := st.CreateUser("alice", "PM", "pw", store.RolePM)
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := st.CreateUser("bob", "观看者", "pw", store.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	srv.refreshMultiUser()
	ts := newHTTPTestServer(t, srv.Handler())

	cookieOf := func(u *store.User) *http.Cookie {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		srv.issueUserCookie(t, req, w, auth.Claims{
			UserID: u.ID, Role: u.Role, TokenVersion: u.TokenVersion,
		})
		return w.Result().Cookies()[0]
	}

	// pm / viewer：GET 与 POST 均 403
	for _, u := range []*store.User{pm, viewer} {
		c := cookieOf(u)
		resp := get(t, ts, dedupURL, c)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("角色 %s GET 状态码 = %d，期望 403", u.Role, resp.StatusCode)
		}
		req, _ := http.NewRequest(http.MethodPost, ts.URL+dedupURL, strings.NewReader(""))
		req.AddCookie(c)
		post, err := noRedirectClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		post.Body.Close()
		if post.StatusCode != http.StatusForbidden {
			t.Errorf("角色 %s POST 状态码 = %d，期望 403", u.Role, post.StatusCode)
		}
	}

	// admin：GET 放行 200（srv.library 为 nil 的 RBAC 夹具不应到达 handler 内解引用，
	// 但 admin 通过权限闸口后 handler 会访问 library；这里仅断言非 403）
	adminResp := get(t, ts, dedupURL, cookieOf(admin))
	adminResp.Body.Close()
	if adminResp.StatusCode == http.StatusForbidden {
		t.Fatal("admin 不应被 403")
	}
}

// TestDedupUnauthenticated 单密码模式未登录：JSON 接口 401。
func TestDedupUnauthenticated(t *testing.T) {
	_, ts := newTestServer(t, "secret-pass")
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req, _ := http.NewRequest(method, ts.URL+dedupURL, strings.NewReader(""))
		resp, err := noRedirectClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s 未登录状态码 = %d，期望 401", method, resp.StatusCode)
		}
	}
}

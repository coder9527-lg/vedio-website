package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/jobstatus"
	"github.com/coder9527-lg/vedio-website/internal/media"
	"github.com/coder9527-lg/vedio-website/internal/store"
)

// 本文件锁定 REQ-003 后台任务可视化的路由契约：
// 页面与同源 JSON 接口均挂 system.health（admin 专属），覆盖鉴权矩阵、
// 匿名降级、nil 注册表空态、停用/事件驱动/未运行等边界渲染，以及自定义时间序列化。

// newJobRBACServer 构造带访问密码、多用户（admin/pm/viewer）且注入任务注册表的服务。
func newJobRBACServer(t *testing.T, reg *jobstatus.Registry) (*Server, *httptest.Server, *store.User, *store.User, *store.User) {
	t.Helper()
	srv := newRBACTestServer(t)
	// newRBACTestServer 的 library 为 nil，仅适合鉴权探测；首页导航用例需要真实媒体库，补一个临时库
	lib := media.NewLibrary(t.TempDir(), media.DefaultExts)
	if _, err := lib.Scan(); err != nil {
		t.Fatalf("扫描测试媒体库失败: %v", err)
	}
	srv.library = lib
	admin, err := srv.store.CreateUser("root", "超管", "pw", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	pm, err := srv.store.CreateUser("alice", "内容管理员", "pw", store.RolePM)
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := srv.store.CreateUser("bob", "观看者", "pw", store.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	srv.refreshMultiUser()
	if reg == nil {
		reg = jobstatus.New()
	}
	srv.SetJobRegistry(reg)
	ts := newHTTPTestServer(t, srv.Handler())
	return srv, ts, admin, pm, viewer
}

// TestJobsAdminSeesPageAndAPI admin 可访问页面与接口，且各任务字段完整渲染。
func TestJobsAdminSeesPageAndAPI(t *testing.T) {
	reg := jobstatus.New()
	// 一个已成功运行过的周期任务
	reg.Register(jobstatus.KeyRescan, jobstatus.Status{
		Name: "定时全量兜底扫描", Enabled: true, Interval: time.Hour,
	})
	reg.RecordSuccess(jobstatus.KeyRescan, "全量扫描完成，索引视频 3 个")
	// 一个从未运行的停用任务
	reg.Register(jobstatus.KeyShareCleanup, jobstatus.Status{
		Name: "过期分享清理", Enabled: false, Interval: time.Hour,
	})
	// 一个事件驱动任务
	reg.Register(jobstatus.KeyWatcher, jobstatus.Status{
		Name: "文件监听", Enabled: true, EventDriven: true, Interval: 2 * time.Second,
	})

	srv, ts, admin, _, _ := newJobRBACServer(t, reg)

	pageResp := get(t, ts, "/admin/jobs", userCookie(t, srv, admin))
	defer pageResp.Body.Close()
	if pageResp.StatusCode != http.StatusOK {
		t.Fatalf("admin 访问页面应 200，实际 %d", pageResp.StatusCode)
	}
	html := readAllString(t, pageResp.Body)
	containsAll(t, html,
		"后台任务",
		"定时全量兜底扫描",
		"过期分享清理",
		"文件监听",
		"运行中",
		"已停用",
		"事件驱动（防抖 2 秒）",
		"1 小时",
		"全量扫描完成，索引视频 3 个",
		"—", // 事件驱动与停用任务的下次预计
	)
	if strings.Contains(html, "0001-01-01") {
		t.Fatal("页面不得出现 Go 零值时间 0001-01-01")
	}
	// 从未运行的停用任务显示“尚未运行”
	if !strings.Contains(html, "尚未运行") {
		t.Fatal("从未运行的任务应显示“尚未运行”")
	}

	// JSON 接口结构与字段
	resp := get(t, ts, "/api/v1/admin/jobs", userCookie(t, srv, admin))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin 访问接口应 200，实际 %d", resp.StatusCode)
	}
	var payload struct {
		Count int `json:"count"`
		Jobs  []struct {
			Key         string          `json:"key"`
			Name        string          `json:"name"`
			Enabled     bool            `json:"enabled"`
			EventDriven bool            `json:"eventDriven"`
			LastRun     json.RawMessage `json:"lastRun"`
			NextRun     json.RawMessage `json:"nextRun"`
			LastResult  string          `json:"lastResult"`
			LastError   string          `json:"lastError"`
		} `json:"jobs"`
	}
	raw, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("解析接口 JSON 失败: %v body=%s", err, raw)
	}
	if payload.Count != 3 || len(payload.Jobs) != 3 {
		t.Fatalf("应返回 3 个任务，实际 count=%d len=%d", payload.Count, len(payload.Jobs))
	}
	// 停用且从未运行的分享清理：时间字段必须是 null，而非 0001 脏时间
	for _, j := range payload.Jobs {
		if j.Key == jobstatus.KeyShareCleanup {
			if string(j.LastRun) != "null" || string(j.NextRun) != "null" {
				t.Fatalf("未运行任务时间应为 null，实际 lastRun=%s nextRun=%s", j.LastRun, j.NextRun)
			}
		}
		if j.Key == jobstatus.KeyWatcher && string(j.NextRun) != "null" {
			t.Fatalf("事件驱动任务 nextRun 应为 null，实际 %s", j.NextRun)
		}
		if j.Key == jobstatus.KeyRescan && string(j.LastRun) == "null" {
			t.Fatal("已运行任务 lastRun 不应为 null")
		}
	}
}

// TestJobsForbiddenForPMAndViewer 权限不足：页面与接口均 403。
func TestJobsForbiddenForPMAndViewer(t *testing.T) {
	srv, ts, _, pm, viewer := newJobRBACServer(t, nil)

	for _, u := range []*store.User{pm, viewer} {
		cookie := userCookie(t, srv, u)

		resp := get(t, ts, "/admin/jobs", cookie)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s 访问页面应 403，实际 %d", u.Role, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Fatalf("页面 403 应渲染 HTML，实际 Content-Type=%s", ct)
		}
		resp.Body.Close()

		apiResp := get(t, ts, "/api/v1/admin/jobs", cookie)
		if apiResp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s 访问接口应 403，实际 %d", u.Role, apiResp.StatusCode)
		}
		apiResp.Body.Close()
	}
}

// TestJobsAnonymousRedirectAnd401 开启认证但未登录：页面 303 跳登录，接口 401。
func TestJobsAnonymousRedirectAnd401(t *testing.T) {
	srv, ts := newTestServer(t, "secret")
	srv.SetJobRegistry(jobstatus.New())

	resp := get(t, ts, "/admin/jobs")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Fatalf("未登录页面应 303 跳登录，实际 %d loc=%s",
			resp.StatusCode, resp.Header.Get("Location"))
	}

	code, body := doJSON(t, ts, http.MethodGet, "/api/v1/admin/jobs", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("未登录接口应 401，实际 %d", code)
	}
	if body["error"] != "unauthorized" {
		t.Fatalf("401 响应不符合预期: %v", body)
	}
}

// TestJobsAuthDisabledAllowsAnonymous 无认证匿名模式：页面/接口直接可访问。
func TestJobsAuthDisabledAllowsAnonymous(t *testing.T) {
	srv, ts := newTestServer(t, "")
	srv.SetJobRegistry(jobstatus.New())

	code, html := getHTML(t, ts, "/admin/jobs")
	if code != http.StatusOK {
		t.Fatalf("匿名模式页面应 200，实际 %d", code)
	}
	if !strings.Contains(html, "后台任务") {
		t.Fatal("匿名模式页面应正常渲染")
	}

	apiCode, body := doJSON(t, ts, http.MethodGet, "/api/v1/admin/jobs", nil)
	if apiCode != http.StatusOK {
		t.Fatalf("匿名模式接口应 200，实际 %d", apiCode)
	}
	if _, ok := body["jobs"]; !ok {
		t.Fatalf("接口应含 jobs 字段: %v", body)
	}
}

// TestJobsNilRegistryShowsEmptyState 注册表为 nil（装配遗漏防御）：页面空态不 panic、接口空数组。
func TestJobsNilRegistryShowsEmptyState(t *testing.T) {
	// newTestServer 默认不注入注册表，srv.jobs 保持 nil
	_, ts := newTestServer(t, "")

	code, html := getHTML(t, ts, "/admin/jobs")
	if code != http.StatusOK {
		t.Fatalf("nil 注册表页面应 200，实际 %d", code)
	}
	if !strings.Contains(html, "暂无已登记的后台任务") {
		t.Fatal("nil 注册表应渲染空态文案")
	}

	apiCode, body := doJSON(t, ts, http.MethodGet, "/api/v1/admin/jobs", nil)
	if apiCode != http.StatusOK {
		t.Fatalf("nil 注册表接口应 200，实际 %d", apiCode)
	}
	if body["count"] != float64(0) {
		t.Fatalf("nil 注册表 count 应为 0，实际 %v", body["count"])
	}
}

// TestJobsFailureShowsErrorStyle 最近一次失败：页面渲染异常徽章与错误文案，且保留上次成功摘要于注册表。
func TestJobsFailureShowsErrorStyle(t *testing.T) {
	reg := jobstatus.New()
	reg.Register(jobstatus.KeyRescan, jobstatus.Status{Name: "定时全量兜底扫描", Enabled: true, Interval: time.Hour})
	reg.RecordSuccess(jobstatus.KeyRescan, "上次成功")
	reg.RecordFailure(jobstatus.KeyRescan, "定时扫描失败: 磁盘只读")

	srv, ts := newTestServer(t, "")
	srv.SetJobRegistry(reg)

	code, html := getHTML(t, ts, "/admin/jobs")
	if code != http.StatusOK {
		t.Fatalf("页面应 200，实际 %d", code)
	}
	containsAll(t, html, "异常", "定时扫描失败: 磁盘只读", "job-status-error", "job-result-error")
}

// TestJobsNavEntryGatedByHealthPerm 导航入口受 system.health 门控：admin 渲染，viewer 不渲染。
func TestJobsNavEntryGatedByHealthPerm(t *testing.T) {
	srv, ts, admin, _, viewer := newJobRBACServer(t, nil)

	adminHome := get(t, ts, "/", userCookie(t, srv, admin))
	defer adminHome.Body.Close()
	adminHTML, _ := io.ReadAll(adminHome.Body)
	if !strings.Contains(string(adminHTML), "/admin/jobs") {
		t.Fatal("admin 首页「更多」下拉应包含后台任务入口")
	}

	viewerHome := get(t, ts, "/", userCookie(t, srv, viewer))
	defer viewerHome.Body.Close()
	viewerHTML, _ := io.ReadAll(viewerHome.Body)
	if strings.Contains(string(viewerHTML), "/admin/jobs") {
		t.Fatal("viewer 首页不应渲染后台任务入口")
	}
}

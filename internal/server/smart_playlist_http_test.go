package server

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/media"
)

// addSmartFixture 在持久化测试服务器的媒体根写入两个额外视频并重扫，返回 name→ID。
func addSmartFixture(t *testing.T, srv *Server) map[string]string {
	t.Helper()
	root := srv.library.Root()
	rels := []string{"alpha.mp4", "beta.mp4"}
	for _, rel := range rels {
		p := filepath.Join(root, rel)
		if err := os.WriteFile(p, []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatalf("重扫失败: %v", err)
	}
	ids := map[string]string{}
	for _, v := range srv.library.List() {
		ids[v.Name] = v.ID
	}
	return ids
}

// TestSmartCenterListsBuiltinRules 中心页列出三条内置规则；无持久化时仅未观看可见。
func TestSmartCenterListsBuiltinRules(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	addSmartFixture(t, srv)

	code, body := getHTML(t, ts, "/smart")
	if code != http.StatusOK {
		t.Fatalf("中心页状态码 = %d", code)
	}
	for _, name := range []string{"未观看", "继续观看", "我的收藏"} {
		if !strings.Contains(body, name) {
			t.Errorf("中心页应包含规则 %q", name)
		}
	}
	if !strings.Contains(body, "data-smart-rules") {
		t.Error("中心页应渲染规则容器")
	}

	// 无持久化：继续观看/收藏依赖 store，不应出现；未观看仍在
	_, tsNoStore := newTestServer(t, "")
	code, body = getHTML(t, tsNoStore, "/smart")
	if code != http.StatusOK {
		t.Fatalf("无持久化中心页状态码 = %d", code)
	}
	if !strings.Contains(body, "未观看") {
		t.Error("无持久化时未观看规则仍应展示")
	}
	if strings.Contains(body, "继续观看") || strings.Contains(body, "我的收藏") {
		t.Error("无持久化时不应展示依赖 store 的规则")
	}
}

// TestSmartUnwatchedRule 未观看规则排除已有进度的视频。
func TestSmartUnwatchedRule(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addSmartFixture(t, srv)

	code, body := getHTML(t, ts, "/smart/unwatched")
	if code != http.StatusOK || !strings.Contains(body, "alpha.mp4") ||
		!strings.Contains(body, "beta.mp4") {
		t.Fatalf("初始全部视频应未观看，code=%d", code)
	}

	// 给 alpha 写有效进度后，它应从未观看清单消失
	if status, _ := doJSON(t, ts, http.MethodPut, "/api/v1/videos/"+ids["alpha"]+"/progress",
		map[string]float64{"position": 60, "duration": 100}); status != http.StatusOK {
		t.Fatalf("写进度失败，状态码 = %d", status)
	}
	code, body = getHTML(t, ts, "/smart/unwatched")
	if code != http.StatusOK {
		t.Fatalf("状态码 = %d", code)
	}
	if strings.Contains(body, "alpha.mp4") {
		t.Error("已有进度的 alpha 不应出现在未观看清单")
	}
	if !strings.Contains(body, "beta.mp4") {
		t.Error("无进度的 beta 应保留在未观看清单")
	}
}

// TestSmartContinueRule 继续观看只收有效进度（>5s 且 <95%），并排除已看完/片头抖动。
func TestSmartContinueRule(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addSmartFixture(t, srv)

	// 空清单空态
	code, body := getHTML(t, ts, "/smart/continue")
	if code != http.StatusOK || !strings.Contains(body, "data-smart-empty") {
		t.Fatalf("无进度时应显示空态，code=%d", code)
	}

	// alpha 有效进度 → 入选
	doJSON(t, ts, http.MethodPut, "/api/v1/videos/"+ids["alpha"]+"/progress",
		map[string]float64{"position": 50, "duration": 100})
	// beta 已看到 98% → 视为看完，不入选
	doJSON(t, ts, http.MethodPut, "/api/v1/videos/"+ids["beta"]+"/progress",
		map[string]float64{"position": 98, "duration": 100})

	code, body = getHTML(t, ts, "/smart/continue")
	if code != http.StatusOK {
		t.Fatalf("状态码 = %d", code)
	}
	if !strings.Contains(body, "alpha.mp4") {
		t.Error("有效进度的 alpha 应出现在继续观看")
	}
	if strings.Contains(body, "beta.mp4") {
		t.Error("已看完的 beta 不应出现在继续观看")
	}
}

// TestSmartFavoritesRule 收藏规则实时反映收藏状态。
func TestSmartFavoritesRule(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addSmartFixture(t, srv)

	code, body := getHTML(t, ts, "/smart/favorites")
	if code != http.StatusOK || !strings.Contains(body, "data-smart-empty") {
		t.Fatalf("无收藏时应空态，code=%d", code)
	}

	if status, _ := doJSON(t, ts, http.MethodPost, "/api/v1/videos/"+ids["beta"]+"/favorite",
		map[string]any{}); status != http.StatusOK {
		t.Fatalf("收藏失败，状态码 = %d", status)
	}
	code, body = getHTML(t, ts, "/smart/favorites")
	if code != http.StatusOK || !strings.Contains(body, "beta.mp4") ||
		strings.Contains(body, "alpha.mp4") {
		t.Fatalf("收藏清单应只含 beta，code=%d", code)
	}
}

// TestSmartTagRule 标签规则按标签视频集合实时计算；标签删除/伪造返回 404。
func TestSmartTagRule(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := addSmartFixture(t, srv)

	if status, _ := doJSON(t, ts, http.MethodPut, "/api/v1/videos/"+ids["alpha"]+"/tags",
		map[string]string{"name": "精选"}); status != http.StatusCreated {
		t.Fatalf("打标签失败，状态码 = %d", status)
	}

	// 中心页应出现标签规则卡片与正确链接
	_, body := getHTML(t, ts, "/smart")
	wantURL := "/smart/tag?name=" + url.QueryEscape("精选")
	if !strings.Contains(body, wantURL) {
		t.Errorf("中心页应包含标签规则链接 %q", wantURL)
	}

	code, body := getHTML(t, ts, wantURL)
	if code != http.StatusOK || !strings.Contains(body, "alpha.mp4") ||
		strings.Contains(body, "beta.mp4") {
		t.Fatalf("标签清单应只含 alpha，code=%d", code)
	}

	// 不存在的标签 → 404，不静默回退
	code, _ = getHTML(t, ts, "/smart/tag?name="+url.QueryEscape("幽灵标签"))
	if code != http.StatusNotFound {
		t.Errorf("幽灵标签应 404，实际 %d", code)
	}
}

// TestSmartRuleGuards 非法规则名 404；无持久化访问 store 依赖规则 404。
func TestSmartRuleGuards(t *testing.T) {
	_, ts, _ := newPersistTestServer(t)
	if code, _ := getHTML(t, ts, "/smart/not-a-rule"); code != http.StatusNotFound {
		t.Errorf("非法规则应 404，实际 %d", code)
	}

	_, tsNoStore := newTestServer(t, "")
	for _, p := range []string{"/smart/continue", "/smart/favorites", "/smart/tag?name=x"} {
		if code, _ := getHTML(t, tsNoStore, p); code != http.StatusNotFound {
			t.Errorf("无持久化访问 %s 应 404，实际 %d", p, code)
		}
	}
	// 未观看不依赖 store，无持久化仍可访问
	if code, _ := getHTML(t, tsNoStore, "/smart/unwatched"); code != http.StatusOK {
		t.Errorf("无持久化访问未观看应 200，实际 %d", code)
	}
}

// smartFixture 在媒体根写入一组命名视频并重扫，返回 片名(去扩展名)→ID，便于按语义构造用例。
func smartFixture(t *testing.T, srv *Server, names ...string) map[string]string {
	t.Helper()
	root := srv.library.Root()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(root, n), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := srv.library.Scan(); err != nil {
		t.Fatalf("重扫失败: %v", err)
	}
	ids := map[string]string{}
	for _, v := range srv.library.List() {
		ids[v.Name] = v.ID // v.Name 为去扩展名片名，与既有 addSmartFixture 口径一致
	}
	return ids
}

// smartID 按文件名（含扩展名）取其去扩展名片名对应的 ID。
func smartID(ids map[string]string, fileName string) string {
	return ids[strings.TrimSuffix(fileName, filepath.Ext(fileName))]
}

// setSmartMeta 给指定视频写入年份/片长元信息。
func setSmartMeta(t *testing.T, srv *Server, id, year string, runtime int) {
	t.Helper()
	srv.library.SetMetadata(id, &media.Metadata{Title: "测试片", Year: year, Runtime: runtime})
}

// containsNone 断言 html 不包含任一子串（containsAll 助手已在 nav_organize_http_test.go 定义）。
func containsNone(body string, names ...string) bool {
	for _, n := range names {
		if strings.Contains(body, n) {
			return false
		}
	}
	return true
}

// TestSmartTopRatedRule 高分佳作：评分 >=4 星入选，按评分降序、同档按路径。
func TestSmartTopRatedRule(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := smartFixture(t, srv, "a5.mp4", "b4.mp4", "c3.mp4", "d0.mp4")
	if err := srv.store.SetRating(smartID(ids, "a5.mp4"), 5); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SetRating(smartID(ids, "b4.mp4"), 4); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SetRating(smartID(ids, "c3.mp4"), 3); err != nil {
		t.Fatal(err)
	}

	code, body := getHTML(t, ts, "/smart/top-rated")
	if code != http.StatusOK {
		t.Fatalf("状态码 = %d", code)
	}
	containsAll(t, body, "a5.mp4", "b4.mp4")
	if !containsNone(body, "c3.mp4", "d0.mp4") {
		t.Fatalf("高分清单不应包含 3 星/未评分视频：%s", body)
	}
	// 评分降序：5 星 a5 在 4 星 b4 之前
	if strings.Index(body, "a5.mp4") >= strings.Index(body, "b4.mp4") {
		t.Error("高分清单应按评分降序，a5 在 b4 之前")
	}
}

// TestSmartRecentRule 近年新片：近 5 年有效年份入选，按年份降序，未知年份排除。
func TestSmartRecentRule(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := smartFixture(t, srv, "cur.mp4", "mid.mp4", "edge.mp4", "old.mp4", "noyear.mp4")
	y := time.Now().Year()
	setSmartMeta(t, srv, smartID(ids, "cur.mp4"), strconv.Itoa(y), 100)
	setSmartMeta(t, srv, smartID(ids, "mid.mp4"), strconv.Itoa(y-3), 100)
	setSmartMeta(t, srv, smartID(ids, "edge.mp4"), strconv.Itoa(y-4), 100) // 恰在窗口下界，入选
	setSmartMeta(t, srv, smartID(ids, "old.mp4"), strconv.Itoa(y-5), 100)  // 超出窗口，排除
	setSmartMeta(t, srv, smartID(ids, "noyear.mp4"), "未知", 100)          // 年份不可解析，排除

	code, body := getHTML(t, ts, "/smart/recent")
	if code != http.StatusOK {
		t.Fatalf("状态码 = %d", code)
	}
	containsAll(t, body, "cur.mp4", "mid.mp4", "edge.mp4")
	if !containsNone(body, "old.mp4", "noyear.mp4") {
		t.Fatalf("近年清单口径错误：%s", body)
	}
	// 年份降序：cur 在前、edge 在后
	if !(strings.Index(body, "cur.mp4") < strings.Index(body, "mid.mp4") &&
		strings.Index(body, "mid.mp4") < strings.Index(body, "edge.mp4")) {
		t.Error("近年清单应按年份降序")
	}

	// 兼容完整日期写法
	setSmartMeta(t, srv, smartID(ids, "noyear.mp4"), strconv.Itoa(y-1)+"-05-03", 100)
	_, body = getHTML(t, ts, "/smart/recent")
	if !strings.Contains(body, "noyear.mp4") {
		t.Error("完整日期字符串应能解析年份并入选")
	}
}

// TestSmartShortRule 短片速看：0<片长<=30 入选，按片长升序，零值/超长排除。
func TestSmartShortRule(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := smartFixture(t, srv, "s10.mp4", "s30.mp4", "s31.mp4", "s0.mp4", "smeta.mp4")
	y := time.Now().Year()
	setSmartMeta(t, srv, smartID(ids, "s10.mp4"), strconv.Itoa(y), 10)
	setSmartMeta(t, srv, smartID(ids, "s30.mp4"), strconv.Itoa(y), 30) // 恰在上界，入选
	setSmartMeta(t, srv, smartID(ids, "s31.mp4"), strconv.Itoa(y), 31)
	setSmartMeta(t, srv, smartID(ids, "s0.mp4"), strconv.Itoa(y), 0) // 片长缺失零值，排除
	// smeta 不写元数据，Metadata 为 nil，应安全排除

	code, body := getHTML(t, ts, "/smart/short")
	if code != http.StatusOK {
		t.Fatalf("状态码 = %d", code)
	}
	containsAll(t, body, "s10.mp4", "s30.mp4")
	if !containsNone(body, "s31.mp4", "s0.mp4", "smeta.mp4") {
		t.Fatalf("短片清单口径错误：%s", body)
	}
	if strings.Index(body, "s10.mp4") >= strings.Index(body, "s30.mp4") {
		t.Error("短片清单应按片长升序，s10 在 s30 之前")
	}
}

// TestSmartTopRatedRecentRule 高分新片 AND 组合：评分与年份两条件同时满足。
func TestSmartTopRatedRecentRule(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := smartFixture(t, srv, "both.mp4", "staronly.mp4", "newonly.mp4", "none.mp4")
	y := time.Now().Year()
	setSmartMeta(t, srv, smartID(ids, "both.mp4"), strconv.Itoa(y-1), 100)
	setSmartMeta(t, srv, smartID(ids, "staronly.mp4"), strconv.Itoa(y-10), 100) // 高分但太旧
	setSmartMeta(t, srv, smartID(ids, "newonly.mp4"), strconv.Itoa(y-1), 100)  // 够新但评分不足
	setSmartMeta(t, srv, smartID(ids, "none.mp4"), strconv.Itoa(y-1), 100)
	mustRate := func(name string, stars int) {
		if err := srv.store.SetRating(smartID(ids, name), stars); err != nil {
			t.Fatal(err)
		}
	}
	mustRate("both.mp4", 5)
	mustRate("staronly.mp4", 5)
	mustRate("newonly.mp4", 3)
	mustRate("none.mp4", 2)

	code, body := getHTML(t, ts, "/smart/top-rated-recent")
	if code != http.StatusOK || !strings.Contains(body, "both.mp4") ||
		!containsNone(body, "staronly.mp4", "newonly.mp4", "none.mp4") {
		t.Fatalf("高分新片 AND 组合口径错误，code=%d body=%s", code, body)
	}

	// 无命中时渲染既有空态
	_, tsEmpty, _ := newPersistTestServer(t)
	code, body = getHTML(t, tsEmpty, "/smart/top-rated-recent")
	if code != http.StatusOK || !strings.Contains(body, "data-smart-empty") {
		t.Fatalf("空清单应显示空态，code=%d", code)
	}
}

// TestSmartNewRulesCenterAndDegrade 中心页出卡计数，零库下降级规则可见性与 404。
func TestSmartNewRulesCenterAndDegrade(t *testing.T) {
	srv, ts, _ := newPersistTestServer(t)
	ids := smartFixture(t, srv, "x.mp4")
	y := time.Now().Year()
	setSmartMeta(t, srv, smartID(ids, "x.mp4"), strconv.Itoa(y), 20)
	if err := srv.store.SetRating(smartID(ids, "x.mp4"), 5); err != nil {
		t.Fatal(err)
	}

	// 中心页出现 4 张新卡片
	code, body := getHTML(t, ts, "/smart")
	if code != http.StatusOK {
		t.Fatalf("中心页状态码 = %d", code)
	}
	for _, name := range []string{"高分佳作", "近年新片", "短片速看", "高分新片"} {
		if !strings.Contains(body, name) {
			t.Errorf("中心页应包含新规则卡片 %q", name)
		}
	}

	// 零数据库：年份/片长规则仍 200，评分规则 404
	_, tsNoStore := newTestServer(t, "")
	for _, p := range []string{"/smart/recent", "/smart/short"} {
		if code, _ := getHTML(t, tsNoStore, p); code != http.StatusOK {
			t.Errorf("无持久化访问 %s 应 200，实际 %d", p, code)
		}
	}
	for _, p := range []string{"/smart/top-rated", "/smart/top-rated-recent"} {
		if code, _ := getHTML(t, tsNoStore, p); code != http.StatusNotFound {
			t.Errorf("无持久化访问 %s 应 404，实际 %d", p, code)
		}
	}
	// 零库中心页：评分卡片隐藏，年份/片长卡片仍在
	_, noStoreBody := getHTML(t, tsNoStore, "/smart")
	if strings.Contains(noStoreBody, "高分佳作") || strings.Contains(noStoreBody, "高分新片") {
		t.Error("无持久化时不应展示评分依赖规则卡片")
	}
	if !strings.Contains(noStoreBody, "近年新片") || !strings.Contains(noStoreBody, "短片速看") {
		t.Error("无持久化时年份/片长规则卡片仍应展示")
	}
}

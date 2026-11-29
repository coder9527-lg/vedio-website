package server

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/auth"
	"github.com/coder9527-lg/vedio-website/internal/store"
)

// REQ-004 全量备份与恢复的 HTTP 层测试。
// store 层的单事务覆盖、悬空跳过、只新建语义已在 internal/store 包内覆盖，
// 本文件聚焦端点契约：鉴权/权限/降级门禁、10 MiB 上限、严格 JSON 校验、
// 响应结构与统计页区块门控。

// downloadBackup 请求全量备份导出，返回状态码、响应头与原始正文，可携带会话 Cookie。
func downloadBackup(t *testing.T, ts *httptest.Server, cookies ...*http.Cookie) (int, http.Header, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/export/backup.json", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := noRedirectClient.Do(req)
	if err != nil {
		t.Fatalf("导出请求失败: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取导出正文失败: %v", err)
	}
	return resp.StatusCode, resp.Header, body
}

// uploadBackup 以 multipart 字段 file 上传备份文件，返回状态码与解析后的 JSON。
func uploadBackup(t *testing.T, ts *httptest.Server, content []byte, cookies ...*http.Cookie) (int, map[string]any) {
	t.Helper()
	return uploadBackupField(t, ts, "file", "backup.json", content, cookies...)
}

// uploadBackupField 可自定义 multipart 字段名；fieldName 传空串表示提交不含文件字段的空表单。
func uploadBackupField(t *testing.T, ts *httptest.Server, fieldName, filename string, content []byte, cookies ...*http.Cookie) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if fieldName != "" {
		fw, err := mw.CreateFormFile(fieldName, filename)
		if err != nil {
			t.Fatalf("创建 multipart 字段失败: %v", err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatalf("写入 multipart 正文失败: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("关闭 multipart writer 失败: %v", err)
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/import/backup", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := noRedirectClient.Do(req)
	if err != nil {
		t.Fatalf("导入请求失败: %v", err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// decodeBackupDoc 把导出字节解析为顶层 map（version/exportedAt/data）。
func decodeBackupDoc(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("备份 JSON 解析失败: %v", err)
	}
	return doc
}

// seedBackupHTTPFixture 借现有高层写入方法铺一份覆盖 10 类数据的夹具，返回前两个视频 ID 与剧 ID。
func seedBackupHTTPFixture(t *testing.T, srv *Server) (string, string, string) {
	t.Helper()
	videos := srv.library.List()
	if len(videos) != 3 {
		t.Fatalf("夹具应有 3 个视频，实际 %d", len(videos))
	}
	v1, v2 := videos[0].ID, videos[1].ID
	shows := srv.library.ListShows()
	if len(shows) != 1 {
		t.Fatalf("夹具应有 1 部剧，实际 %d", len(shows))
	}
	showID := shows[0].ID
	now := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	st := srv.store

	if err := st.SaveProgress(v1, store.ProgressUpdate{
		Position: 30, Duration: 120, WatchDelta: 30, SessionStart: true,
	}); err != nil {
		t.Fatalf("写入进度失败: %v", err)
	}
	if _, err := st.StartWatchEvent(v1, now); err != nil {
		t.Fatalf("写入观影历史失败: %v", err)
	}
	if err := st.SetFavorite(v1, true); err != nil {
		t.Fatalf("写入收藏失败: %v", err)
	}
	if err := st.AddWatchLater(v2); err != nil {
		t.Fatalf("写入稍后再看失败: %v", err)
	}
	if err := st.SetRating(v1, 5); err != nil {
		t.Fatalf("写入评分失败: %v", err)
	}
	if _, _, err := st.SetVideoTag(v1, "动作片"); err != nil {
		t.Fatalf("写入标签失败: %v", err)
	}
	if _, _, err := st.SetVideoTag(v2, "科幻"); err != nil {
		t.Fatalf("写入标签2失败: %v", err)
	}
	pl, err := st.CreatePlaylist("我的片单")
	if err != nil {
		t.Fatalf("创建播放列表失败: %v", err)
	}
	if _, err := st.AddPlaylistItems(pl.ID, []string{v1, v2}); err != nil {
		t.Fatalf("写入播放列表条目失败: %v", err)
	}
	if err := st.UpsertSkipSetting(v1, store.SkipSetting{
		IntroSeconds: 90, OutroSeconds: 30, Enabled: true,
	}); err != nil {
		t.Fatalf("写入跳过设置失败: %v", err)
	}
	if _, err := st.CreateBookmark(v1, 45, "精彩片段"); err != nil {
		t.Fatalf("写入书签失败: %v", err)
	}
	if err := st.AddShowSubscription(showID, now); err != nil {
		t.Fatalf("写入追剧订阅失败: %v", err)
	}
	return v1, v2, showID
}

// newBackupAuthServer 在带库夹具的服务上开启访问密码并建 admin/pm/viewer 三个账号，进入多用户模式。
func newBackupAuthServer(t *testing.T) (*Server, *httptest.Server, *store.User, *store.User, *store.User) {
	t.Helper()
	srv, ts := newPlaylistTestServer(t)
	authn, err := auth.New("pass-123", "test-secret", time.Hour)
	if err != nil {
		t.Fatalf("创建认证器失败: %v", err)
	}
	srv.authenticator = authn
	admin, err := srv.store.CreateUser("root", "超管", "pw", store.RoleAdmin)
	if err != nil {
		t.Fatalf("建 admin 失败: %v", err)
	}
	pm, err := srv.store.CreateUser("alice", "整理者", "pw", store.RolePM)
	if err != nil {
		t.Fatalf("建 pm 失败: %v", err)
	}
	viewer, err := srv.store.CreateUser("bob", "观看者", "pw", store.RoleViewer)
	if err != nil {
		t.Fatalf("建 viewer 失败: %v", err)
	}
	srv.refreshMultiUser()
	return srv, ts, admin, pm, viewer
}

// validEmptyBackup 构造一个可通过严格校验的最小空备份（各分区省略时按空切片处理）。
func validEmptyBackup(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"version":    backupFileVersion,
		"exportedAt": time.Now().UTC().Format(time.RFC3339),
		"data":       map[string]any{},
	})
	if err != nil {
		t.Fatalf("编码空备份失败: %v", err)
	}
	return raw
}

// TestBackupExportEmptyStore 验收 #5：空库导出 200，11 个分区全部为空数组而非 null。
func TestBackupExportEmptyStore(t *testing.T) {
	_, ts := newPlaylistTestServer(t)

	status, header, body := downloadBackup(t, ts)
	if status != http.StatusOK {
		t.Fatalf("空库导出应 200，实际 %d", status)
	}
	if ct := header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type 应为 JSON，实际 %q", ct)
	}
	cd := header.Get("Content-Disposition")
	if !strings.Contains(cd, "attachment") || !strings.Contains(cd, "backup-") || !strings.HasSuffix(cd, `.json"`) {
		t.Fatalf("Content-Disposition 不符: %q", cd)
	}
	doc := decodeBackupDoc(t, body)
	if doc["version"].(float64) != 1 {
		t.Fatalf("version 应为 1，实际 %v", doc["version"])
	}
	if _, ok := doc["exportedAt"].(string); !ok {
		t.Fatalf("exportedAt 应为字符串: %v", doc["exportedAt"])
	}
	data := doc["data"].(map[string]any)
	wantKeys := []string{
		"progress", "watchEvents", "favorites", "watchLater", "ratings",
		"tags", "videoTags", "playlists", "skipSettings", "bookmarks", "showSubscriptions",
	}
	if len(data) != len(wantKeys) {
		t.Fatalf("data 应有 %d 个分区，实际 %d", len(wantKeys), len(data))
	}
	for _, k := range wantKeys {
		arr, ok := data[k].([]any)
		if !ok {
			t.Fatalf("分区 %s 应为数组（空数组而非 null），实际 %T", k, data[k])
		}
		if len(arr) != 0 {
			t.Fatalf("空库分区 %s 应无数据，实际 %d 条", k, len(arr))
		}
	}

	// 空备份导入另一空库：200 且全部计数为 0
	status, result := uploadBackup(t, ts, body)
	if status != http.StatusOK {
		t.Fatalf("空备份导入应 200，实际 %d body=%v", status, result)
	}
	restored := result["restored"].(map[string]any)
	for k, v := range restored {
		if k != "skippedItems" && v.(float64) != 0 {
			t.Fatalf("空备份恢复计数 %s 应为 0，实际 %v", k, v)
		}
	}
}

// TestBackupExportHeadersAndPartitions 验收 #1：导出文件名、JSON 顶层结构与 10 类数据分区齐备。
func TestBackupExportHeadersAndPartitions(t *testing.T) {
	srv, ts := newPlaylistTestServer(t)
	seedBackupHTTPFixture(t, srv)

	status, header, body := downloadBackup(t, ts)
	if status != http.StatusOK {
		t.Fatalf("导出应 200，实际 %d", status)
	}
	cd := header.Get("Content-Disposition")
	if !strings.HasPrefix(cd, `attachment; filename="backup-`) || !strings.HasSuffix(cd, `.json"`) {
		t.Fatalf("备份文件名不符: %q", cd)
	}
	doc := decodeBackupDoc(t, body)
	data := doc["data"].(map[string]any)
	expectNonEmpty := map[string]int{
		"progress": 1, "watchEvents": 1, "favorites": 1, "watchLater": 1, "ratings": 1,
		"tags": 2, "videoTags": 2, "playlists": 1, "skipSettings": 1,
		"bookmarks": 1, "showSubscriptions": 1,
	}
	for key, want := range expectNonEmpty {
		arr := data[key].([]any)
		if len(arr) != want {
			t.Fatalf("分区 %s 应有 %d 条，实际 %d", key, want, len(arr))
		}
	}
}

// TestBackupImportRoundTripOverwrite 验收 #2、#4：同机导出再导入，9 类表按备份覆盖、
// 时间戳与自增 id 原样还原；标签整表重建不产生重复；再导出的覆盖分区与首份备份逐字段一致。
func TestBackupImportRoundTripOverwrite(t *testing.T) {
	srv, ts := newPlaylistTestServer(t)
	seedBackupHTTPFixture(t, srv)

	_, _, first := downloadBackup(t, ts)
	status, body := uploadBackup(t, ts, first)
	if status != http.StatusOK {
		t.Fatalf("导入应 200，实际 %d body=%v", status, body)
	}
	restored := body["restored"].(map[string]any)
	wantCounts := map[string]float64{
		"progress": 1, "watchEvents": 1, "favorites": 1, "watchLater": 1, "ratings": 1,
		"tags": 2, "tagLinks": 2, "bookmarks": 1, "skipSettings": 1,
		"showSubscriptions": 1, "skippedItems": 0,
	}
	for k, want := range wantCounts {
		if restored[k].(float64) != want {
			t.Fatalf("恢复计数 %s 应 %v，实际 %v（%v）", k, want, restored[k], restored)
		}
	}
	pl := body["playlists"].(map[string]any)
	if pl["created"].(float64) != 1 || pl["addedItems"].(float64) != 2 || pl["skippedItems"].(float64) != 0 {
		t.Fatalf("播放列表恢复计数不符: %v", pl)
	}

	// 再导出：覆盖式 10 个分区（除播放列表）应与首份备份逐字段一致
	_, _, second := downloadBackup(t, ts)
	firstData := decodeBackupDoc(t, first)["data"].(map[string]any)
	secondData := decodeBackupDoc(t, second)["data"].(map[string]any)
	for _, key := range []string{
		"progress", "watchEvents", "favorites", "watchLater", "ratings",
		"tags", "videoTags", "skipSettings", "bookmarks", "showSubscriptions",
	} {
		if !reflect.DeepEqual(firstData[key], secondData[key]) {
			t.Fatalf("往返后分区 %s 不一致:\nwant=%v\n got=%v", key, firstData[key], secondData[key])
		}
	}
	// 标签按备份原样重建（同名不重复）：仍是 2 个且 id/名称不变
	tags := secondData["tags"].([]any)
	if len(tags) != 2 {
		t.Fatalf("标签不应重复创建，应仍为 2 个，实际 %d", len(tags))
	}
	names := map[string]bool{}
	for _, item := range tags {
		names[item.(map[string]any)["name"].(string)] = true
	}
	if !names["动作片"] || !names["科幻"] {
		t.Fatalf("标签名称应原样保留: %v", names)
	}
}

// TestBackupImportOverwritesLocalData 验收 #2：备份中不存在的本机旧数据在覆盖后被清空。
func TestBackupImportOverwritesLocalData(t *testing.T) {
	srv, ts := newPlaylistTestServer(t)
	v1, _, _ := seedBackupHTTPFixture(t, srv)
	videos := srv.library.List()
	extraID := videos[2].ID // 备份中不涉及的第三个视频

	// 先导出基线备份（此时不含 extraID 的任何数据）
	_, _, backup := downloadBackup(t, ts)

	// 备份之后再写入本机旧数据，模拟另一台机器/上一轮残留
	if err := srv.store.SetFavorite(extraID, true); err != nil {
		t.Fatalf("写旧收藏失败: %v", err)
	}
	if err := srv.store.SetRating(extraID, 2); err != nil {
		t.Fatalf("写旧评分失败: %v", err)
	}
	if err := srv.store.SaveProgress(extraID, store.ProgressUpdate{
		Position: 10, Duration: 100, WatchDelta: 10, SessionStart: true,
	}); err != nil {
		t.Fatalf("写旧进度失败: %v", err)
	}

	if status, result := uploadBackup(t, ts, backup); status != http.StatusOK {
		t.Fatalf("导入应 200，实际 %d body=%v", status, result)
	}

	favs, err := srv.store.ListFavorites()
	if err != nil {
		t.Fatalf("回读收藏失败: %v", err)
	}
	if len(favs) != 1 || favs[0].VideoID != v1 {
		t.Fatalf("覆盖后应只剩备份内的 1 条收藏(v1)，实际 %+v", favs)
	}
	ratingMap, _ := srv.store.RatingMap()
	if _, ok := ratingMap[extraID]; ok {
		t.Fatal("旧评分应已被覆盖清空")
	}
	progressMap, _ := srv.store.ProgressMap()
	if _, ok := progressMap[extraID]; ok {
		t.Fatal("旧进度应已被覆盖清空")
	}
}

// TestBackupImportSkipsDangling 验收 #6：悬空视频/剧条目跳过并计数，不写脏数据，其余分区正常。
func TestBackupImportSkipsDangling(t *testing.T) {
	srv, ts := newPlaylistTestServer(t)
	_, _, _ = seedBackupHTTPFixture(t, srv)
	_, _, raw := downloadBackup(t, ts)
	doc := decodeBackupDoc(t, raw)
	data := doc["data"].(map[string]any)
	ghost := "ffffffffffffffff" // 媒体库中必然不存在的 16 位 hex

	// 把收藏、稍后再看、追剧订阅各篡改成悬空引用
	data["favorites"].([]any)[0].(map[string]any)["videoId"] = ghost
	data["watchLater"].([]any)[0].(map[string]any)["videoId"] = ghost
	data["showSubscriptions"].([]any)[0].(map[string]any)["showId"] = ghost
	tampered, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("重新编码备份失败: %v", err)
	}

	status, body := uploadBackup(t, ts, tampered)
	if status != http.StatusOK {
		t.Fatalf("含悬空条目的导入应 200，实际 %d body=%v", status, body)
	}
	restored := body["restored"].(map[string]any)
	if restored["skippedItems"].(float64) != 3 {
		t.Fatalf("悬空跳过应为 3 条，实际 %v（%v）", restored["skippedItems"], restored)
	}
	if restored["favorites"].(float64) != 0 || restored["watchLater"].(float64) != 0 ||
		restored["showSubscriptions"].(float64) != 0 {
		t.Fatalf("悬空的三类条目不应落库: %v", restored)
	}
	// 未被篡改的分区照常写入
	if restored["progress"].(float64) != 1 || restored["tags"].(float64) != 2 ||
		restored["tagLinks"].(float64) != 2 {
		t.Fatalf("有效分区应正常写入: %v", restored)
	}

	// 回读确认悬空数据确实未落库
	_, _, reRaw := downloadBackup(t, ts)
	reData := decodeBackupDoc(t, reRaw)["data"].(map[string]any)
	if len(reData["favorites"].([]any)) != 0 || len(reData["watchLater"].([]any)) != 0 ||
		len(reData["showSubscriptions"].([]any)) != 0 {
		t.Fatal("回读不应出现悬空条目")
	}
}

// TestBackupImportRejectsOversize 验收 #7：超过 10 MiB 返回 413 且不写库。
func TestBackupImportRejectsOversize(t *testing.T) {
	srv, ts := newPlaylistTestServer(t)
	v1, _, _ := seedBackupHTTPFixture(t, srv)

	oversized := bytes.Repeat([]byte(" "), maxBackupImport+1) // 体积判定先于 JSON 解析
	status, body := uploadBackup(t, ts, oversized)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限文件应 413，实际 %d body=%v", status, body)
	}

	// 导入前的收藏必须原样保留，证明未发生写库
	_, _, raw := downloadBackup(t, ts)
	favs := decodeBackupDoc(t, raw)["data"].(map[string]any)["favorites"].([]any)
	if len(favs) != 1 || favs[0].(map[string]any)["videoId"] != v1 {
		t.Fatalf("413 后库内数据应保持导入前状态，实际收藏 %v", favs)
	}
}

// TestBackupImportRejectsMalformed 验收 #8、#9、#11：坏 JSON/未知字段/尾随值/错版本/缺数据/无文件/空文件一律 400 且不写库。
func TestBackupImportRejectsMalformed(t *testing.T) {
	srv, ts := newPlaylistTestServer(t)
	v1, _, _ := seedBackupHTTPFixture(t, srv)

	cases := []struct {
		name    string
		content []byte
	}{
		{"坏 JSON", []byte("{不是合法json")},
		{"未知字段", []byte(`{"version":1,"exportedAt":"2026-11-29T00:00:00Z","data":{},"bogus":1}`)},
		{"尾随多余值", []byte(`{"version":1,"exportedAt":"2026-11-29T00:00:00Z","data":{}}
{}`)},
		{"错版本", []byte(`{"version":99,"exportedAt":"2026-11-29T00:00:00Z","data":{}}`)},
		{"缺数据分区", []byte(`{"version":1,"exportedAt":"2026-11-29T00:00:00Z"}`)},
		{"空文件", []byte(``)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := uploadBackup(t, ts, tc.content)
			if status != http.StatusBadRequest {
				t.Fatalf("%s 应 400，实际 %d body=%v", tc.name, status, body)
			}
			if msg, _ := body["error"].(string); msg == "" {
				t.Fatalf("%s 的 400 应含错误信息", tc.name)
			}
		})
	}

	// 字段名不是 file → 400
	if status, body := uploadBackupField(t, ts, "other", "backup.json", validEmptyBackup(t)); status != http.StatusBadRequest {
		t.Fatalf("非 file 字段应 400，实际 %d body=%v", status, body)
	}
	// 不含任何文件字段的空 multipart → 400
	if status, body := uploadBackupField(t, ts, "", "", nil); status != http.StatusBadRequest {
		t.Fatalf("空表单应 400，实际 %d body=%v", status, body)
	}

	// 全部拒绝后库内数据不变
	_, _, raw := downloadBackup(t, ts)
	favs := decodeBackupDoc(t, raw)["data"].(map[string]any)["favorites"].([]any)
	if len(favs) != 1 || favs[0].(map[string]any)["videoId"] != v1 {
		t.Fatalf("拒绝写入后库内应保持原状，实际收藏 %v", favs)
	}
}

// TestBackupEndpointsRequireStore 验收 #12：未启用持久化时导出/导入均 503。
func TestBackupEndpointsRequireStore(t *testing.T) {
	_, ts := newTestServer(t, "") // store=nil

	status, _, _ := downloadBackup(t, ts)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("无 DB 导出应 503，实际 %d", status)
	}
	if status, body := uploadBackup(t, ts, validEmptyBackup(t)); status != http.StatusServiceUnavailable {
		t.Fatalf("无 DB 导入应 503，实际 %d body=%v", status, body)
	}
}

// TestBackupRBACRoles 验收 #10：未登录 401；登录后 viewer/pm/admin 均可导出与导入
// （content.organize 在 REQ-001 基线中对 viewer 开放，备份恢复沿用该权限点不另设矩阵）。
func TestBackupRBACRoles(t *testing.T) {
	srv, ts, admin, pm, viewer := newBackupAuthServer(t)

	// 未登录：两个端点都 401
	if status, _, _ := downloadBackup(t, ts); status != http.StatusUnauthorized {
		t.Fatalf("未登录导出应 401，实际 %d", status)
	}
	if status, _ := uploadBackup(t, ts, validEmptyBackup(t)); status != http.StatusUnauthorized {
		t.Fatalf("未登录导入应 401，实际 %d", status)
	}

	// 三个登录角色：导出 200、导入 200（viewer 依 REQ-001 持有 content.organize）
	for _, u := range []*store.User{viewer, pm, admin} {
		cookie := userCookie(t, srv, u)
		if status, _, _ := downloadBackup(t, ts, cookie); status != http.StatusOK {
			t.Fatalf("角色 %s 导出应 200，实际 %d", u.Role, status)
		}
		if status, body := uploadBackup(t, ts, validEmptyBackup(t), cookie); status != http.StatusOK {
			t.Fatalf("角色 %s 导入应 200，实际 %d body=%v", u.Role, status, body)
		}
	}
}

// TestBackupPlaylistsAlwaysAppend 验收 #3：同名播放列表只新建不覆盖，原列表条目保持不变。
func TestBackupPlaylistsAlwaysAppend(t *testing.T) {
	srv, ts := newPlaylistTestServer(t)
	seedBackupHTTPFixture(t, srv)

	_, _, backup := downloadBackup(t, ts)
	if status, body := uploadBackup(t, ts, backup); status != http.StatusOK {
		t.Fatalf("导入应 200，实际 %d body=%v", status, body)
	}
	summaries, err := srv.store.ListPlaylists()
	if err != nil {
		t.Fatalf("查询播放列表失败: %v", err)
	}
	if len(summaries) != 2 {
		t.Fatalf("只新建语义下应有 2 个同名列表，实际 %d", len(summaries))
	}
	for _, sm := range summaries {
		if sm.Name != "我的片单" {
			t.Fatalf("列表名称应保持一致，实际 %q", sm.Name)
		}
		pl, err := srv.store.GetPlaylist(sm.ID)
		if err != nil || pl == nil {
			t.Fatalf("读取列表失败: %v", err)
		}
		if len(pl.Items) != 2 {
			t.Fatalf("原列表不应被覆盖，应仍含 2 条目，实际 %d", len(pl.Items))
		}
	}
}

// TestStatsBackupPanelGating 验收 #13：统计页备份区块的持久化门控与 content.organize 权限门控。
func TestStatsBackupPanelGating(t *testing.T) {
	// 开启持久化、无认证（零密码全站开放）：区块与导入按钮均渲染
	_, tsOn := newPlaylistTestServer(t)
	code, body := getHTML(t, tsOn, "/stats")
	if code != http.StatusOK {
		t.Fatalf("/stats 应 200，实际 %d", code)
	}
	for _, want := range []string{
		"数据备份与恢复",
		`id="backup-import-btn"`,
		"/api/v1/export/backup.json",
		"此操作不可撤销",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("开启持久化的统计页缺少 %q", want)
		}
	}

	// 未启用持久化：区块整体隐藏
	_, tsOff := newTestServer(t, "")
	code, body = getHTML(t, tsOff, "/stats")
	if code != http.StatusOK {
		t.Fatalf("无 DB 统计页应 200，实际 %d", code)
	}
	if strings.Contains(body, "backup-panel") || strings.Contains(body, "数据备份与恢复") {
		t.Fatal("未启用持久化时不应渲染备份区块")
	}

	// 多用户模式：viewer/pm/admin 均持有 content.organize（REQ-001 基线），导入按钮对三者渲染
	srv, tsAuth, admin, pm, viewer := newBackupAuthServer(t)
	for _, u := range []*store.User{viewer, pm, admin} {
		page := get(t, tsAuth, "/stats", userCookie(t, srv, u))
		html := readAllString(t, page.Body)
		page.Body.Close()
		if !strings.Contains(html, `id="backup-import-btn"`) {
			t.Fatalf("角色 %s 应看到导入按钮", u.Role)
		}
		if strings.Contains(html, "恢复需整理者权限") {
			t.Fatalf("角色 %s 不应看到无权限提示", u.Role)
		}
	}
	// 未登录访问统计页：认证中间件重定向登录（302），不渲染页面
	loginRedirect := get(t, tsAuth, "/stats")
	loginRedirect.Body.Close()
	if loginRedirect.StatusCode != http.StatusSeeOther {
		t.Fatalf("未登录访问 /stats 应 302 跳登录，实际 %d", loginRedirect.StatusCode)
	}
}

package store

import (
	"testing"
	"time"
)

// seedBackupFixture 用现有高层方法在 st 中铺一份覆盖 10 类数据的夹具。
// 标签与播放列表等无法指定时间/id 的表接受系统默认值，往返断言只核对可控制字段。
func seedBackupFixture(t *testing.T, st *Store) {
	t.Helper()
	base := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)

	if err := st.SaveProgress("vid-1", ProgressUpdate{
		Position: 30, Duration: 120, WatchDelta: 30, SessionStart: true,
	}); err != nil {
		t.Fatalf("写入进度失败: %v", err)
	}
	if _, err := st.StartWatchEvent("vid-1", base); err != nil {
		t.Fatalf("写入观影历史失败: %v", err)
	}
	if err := st.SetFavorite("vid-1", true); err != nil {
		t.Fatalf("写入收藏失败: %v", err)
	}
	if err := st.AddWatchLater("vid-2"); err != nil {
		t.Fatalf("写入稍后再看失败: %v", err)
	}
	if err := st.SetRating("vid-1", 5); err != nil {
		t.Fatalf("写入评分失败: %v", err)
	}
	if _, _, err := st.SetVideoTag("vid-1", "动作片"); err != nil {
		t.Fatalf("写入标签失败: %v", err)
	}
	if _, _, err := st.SetVideoTag("vid-2", "科幻"); err != nil {
		t.Fatalf("写入标签2失败: %v", err)
	}
	pl, err := st.CreatePlaylist("我的片单")
	if err != nil {
		t.Fatalf("创建播放列表失败: %v", err)
	}
	if _, err := st.AddPlaylistItems(pl.ID, []string{"vid-1", "vid-2"}); err != nil {
		t.Fatalf("写入播放列表条目失败: %v", err)
	}
	if err := st.UpsertSkipSetting("vid-1", SkipSetting{
		IntroSeconds: 90, OutroSeconds: 30, Enabled: true,
	}); err != nil {
		t.Fatalf("写入跳过设置失败: %v", err)
	}
	if _, err := st.CreateBookmark("vid-1", 45, "精彩片段"); err != nil {
		t.Fatalf("写入书签失败: %v", err)
	}
	if err := st.AddShowSubscription("show-1", base); err != nil {
		t.Fatalf("写入追剧订阅失败: %v", err)
	}
}

// TestBackupRestoreRoundTrip 验证全量备份后清空再恢复，10 类数据可完整还原。
func TestBackupRestoreRoundTrip(t *testing.T) {
	src := openTestStore(t)
	seedBackupFixture(t, src)

	backup, err := src.BackupAll()
	if err != nil {
		t.Fatalf("全量备份失败: %v", err)
	}
	if len(backup.Progress) != 1 || len(backup.WatchEvents) != 1 ||
		len(backup.Favorites) != 1 || len(backup.WatchLater) != 1 ||
		len(backup.Ratings) != 1 || len(backup.Tags) != 2 ||
		len(backup.VideoTags) != 2 || len(backup.Playlists) != 1 ||
		len(backup.SkipSettings) != 1 || len(backup.Bookmarks) != 1 ||
		len(backup.ShowSubscriptions) != 1 {
		t.Fatalf("备份分区数量不符: %+v", backup)
	}
	// 标签时间应为非空 RFC3339
	if _, err := time.Parse(time.RFC3339, backup.Tags[0].CreatedAt); err != nil {
		t.Fatalf("标签创建时间应为 RFC3339: %v", err)
	}

	// 恢复到一个全新空库，不带悬空过滤（全部视为存在）
	dst := openTestStore(t)
	counts, err := dst.RestoreBackup(backup, BackupRestoreOptions{})
	if err != nil {
		t.Fatalf("覆盖式恢复失败: %v", err)
	}
	if counts.Progress != 1 || counts.WatchEvents != 1 || counts.Favorites != 1 ||
		counts.WatchLater != 1 || counts.Ratings != 1 || counts.Tags != 2 ||
		counts.TagLinks != 2 || counts.Bookmarks != 1 || counts.SkipSettings != 1 ||
		counts.ShowSubscriptions != 1 || counts.SkippedItems != 0 {
		t.Fatalf("恢复计数不符: %+v", counts)
	}

	// 播放列表走只新建恢复
	plCounts, err := dst.RestorePlaylistsAppend(backup.Playlists, nil)
	if err != nil {
		t.Fatalf("播放列表恢复失败: %v", err)
	}
	if plCounts.Created != 1 || plCounts.AddedItems != 2 || plCounts.SkippedItems != 0 {
		t.Fatalf("播放列表恢复计数不符: %+v", plCounts)
	}

	// 再备份一次目标库，两份备份的可持久化内容应一致
	reBackup, err := dst.BackupAll()
	if err != nil {
		t.Fatalf("恢复后再次备份失败: %v", err)
	}
	assertBackupsEqual(t, backup, reBackup)
}

// assertBackupsEqual 核对两份备份在关键持久化字段上一致（播放列表 ID 重新生成故不比结构指针）。
func assertBackupsEqual(t *testing.T, want, got *BackupData) {
	t.Helper()
	if len(got.Progress) != len(want.Progress) {
		t.Fatalf("进度条数 want=%d got=%d", len(want.Progress), len(got.Progress))
	}
	if got.Progress[0].VideoID != want.Progress[0].VideoID ||
		got.Progress[0].Position != want.Progress[0].Position ||
		got.Progress[0].PlayCount != want.Progress[0].PlayCount ||
		got.Progress[0].Completed != want.Progress[0].Completed {
		t.Fatalf("进度内容不符: want=%+v got=%+v", want.Progress[0], got.Progress[0])
	}
	if len(got.WatchEvents) != len(want.WatchEvents) ||
		got.WatchEvents[0].ID != want.WatchEvents[0].ID ||
		got.WatchEvents[0].VideoID != want.WatchEvents[0].VideoID {
		t.Fatalf("观影历史不符: want=%+v got=%+v", want.WatchEvents, got.WatchEvents)
	}
	if len(got.Tags) != len(want.Tags) || got.Tags[0].ID != want.Tags[0].ID ||
		got.Tags[0].Name != want.Tags[0].Name {
		t.Fatalf("标签不符: want=%+v got=%+v", want.Tags, got.Tags)
	}
	if len(got.VideoTags) != len(want.VideoTags) ||
		got.VideoTags[0].TagID != want.VideoTags[0].TagID ||
		got.VideoTags[0].VideoID != want.VideoTags[0].VideoID {
		t.Fatalf("标签关联不符: want=%+v got=%+v", want.VideoTags, got.VideoTags)
	}
	if len(got.Bookmarks) != len(want.Bookmarks) ||
		got.Bookmarks[0].ID != want.Bookmarks[0].ID ||
		got.Bookmarks[0].Note != want.Bookmarks[0].Note {
		t.Fatalf("书签不符: want=%+v got=%+v", want.Bookmarks, got.Bookmarks)
	}
	if len(got.SkipSettings) != len(want.SkipSettings) ||
		got.SkipSettings[0].VideoID != want.SkipSettings[0].VideoID ||
		got.SkipSettings[0].IntroSeconds != want.SkipSettings[0].IntroSeconds {
		t.Fatalf("跳过设置不符: want=%+v got=%+v", want.SkipSettings, got.SkipSettings)
	}
	if len(got.ShowSubscriptions) != len(want.ShowSubscriptions) ||
		got.ShowSubscriptions[0].ShowID != want.ShowSubscriptions[0].ShowID {
		t.Fatalf("追剧订阅不符: want=%+v got=%+v", want.ShowSubscriptions, got.ShowSubscriptions)
	}
	if len(got.Playlists) != len(want.Playlists) ||
		got.Playlists[0].Name != want.Playlists[0].Name ||
		len(got.Playlists[0].Items) != len(want.Playlists[0].Items) {
		t.Fatalf("播放列表不符: want=%+v got=%+v", want.Playlists, got.Playlists)
	}
}

// TestBackupEmptyStore 验证空库备份各分区为空切片而非 nil，恢复不报错。
func TestBackupEmptyStore(t *testing.T) {
	st := openTestStore(t)
	backup, err := st.BackupAll()
	if err != nil {
		t.Fatalf("空库备份失败: %v", err)
	}
	if backup.Progress == nil || backup.Tags == nil || backup.Playlists == nil ||
		backup.ShowSubscriptions == nil || backup.VideoTags == nil {
		t.Fatalf("空库备份各分区应为空切片而非 nil: %+v", backup)
	}
	if len(backup.Progress) != 0 || len(backup.Playlists) != 0 {
		t.Fatalf("空库备份不应含数据")
	}
	dst := openTestStore(t)
	if _, err := dst.RestoreBackup(backup, BackupRestoreOptions{}); err != nil {
		t.Fatalf("空备份恢复失败: %v", err)
	}
}

// TestRestoreDanglingSkip 验证悬空视频/剧条目被跳过并计数，不写脏数据。
func TestRestoreDanglingSkip(t *testing.T) {
	st := openTestStore(t)
	seedBackupFixture(t, st)
	backup, err := st.BackupAll()
	if err != nil {
		t.Fatalf("备份失败: %v", err)
	}

	dst := openTestStore(t)
	// 媒体库只有 vid-1：vid-2 与 show-1 均悬空
	opts := BackupRestoreOptions{
		VideoExists: func(id string) bool { return id == "vid-1" },
		ShowExists:  func(id string) bool { return false },
	}
	counts, err := dst.RestoreBackup(backup, opts)
	if err != nil {
		t.Fatalf("带悬空过滤的恢复失败: %v", err)
	}
	// vid-2 出现在 watch_later 与一条标签关联，show-1 一条订阅，共跳过 3 条
	if counts.SkippedItems != 3 {
		t.Fatalf("悬空跳过数应为 3，实际 %d（%+v）", counts.SkippedItems, counts)
	}
	if counts.WatchLater != 0 || counts.ShowSubscriptions != 0 {
		t.Fatalf("悬空的稍后再看与追剧订阅不应落库")
	}
	if counts.TagLinks != 1 {
		t.Fatalf("仅 vid-1 的标签关联应落库，实际 %d", counts.TagLinks)
	}
	// 标签本身仍全部重建（标签不绑定视频存在性）
	if counts.Tags != 2 {
		t.Fatalf("标签应全部重建，实际 %d", counts.Tags)
	}

	// 播放列表恢复同样过滤悬空：vid-2 条目跳过
	plCounts, err := dst.RestorePlaylistsAppend(backup.Playlists, opts.VideoExists)
	if err != nil {
		t.Fatalf("播放列表恢复失败: %v", err)
	}
	if plCounts.Created != 1 || plCounts.AddedItems != 1 || plCounts.SkippedItems != 1 {
		t.Fatalf("播放列表悬空计数不符: %+v", plCounts)
	}
}

// TestRestoreOverwriteExisting 验证覆盖式恢复会清空目标库原有同类数据。
func TestRestoreOverwriteExisting(t *testing.T) {
	src := openTestStore(t)
	seedBackupFixture(t, src)
	backup, _ := src.BackupAll()

	dst := openTestStore(t)
	// 目标库先写入备份中不存在的额外数据
	if err := dst.SetFavorite("vid-OLD", true); err != nil {
		t.Fatalf("写入旧收藏失败: %v", err)
	}
	if err := dst.SetRating("vid-OLD", 1); err != nil {
		t.Fatalf("写入旧评分失败: %v", err)
	}
	if _, err := dst.RestoreBackup(backup, BackupRestoreOptions{}); err != nil {
		t.Fatalf("覆盖恢复失败: %v", err)
	}
	favs, err := dst.ListFavorites()
	if err != nil {
		t.Fatalf("回读收藏失败: %v", err)
	}
	for _, f := range favs {
		if f.VideoID == "vid-OLD" {
			t.Fatalf("覆盖恢复后旧收藏应已被清空")
		}
	}
	ratingMap, _ := dst.RatingMap()
	if _, ok := ratingMap["vid-OLD"]; ok {
		t.Fatalf("覆盖恢复后旧评分应已被清空")
	}
}

// TestRestorePlaylistsAppendOnly 验证播放列表恢复只新建不覆盖既有列表。
func TestRestorePlaylistsAppendOnly(t *testing.T) {
	st := openTestStore(t)
	seedBackupFixture(t, st)
	backup, _ := st.BackupAll()

	dst := openTestStore(t)
	// 目标库已有同名列表
	existing, err := dst.CreatePlaylist("我的片单")
	if err != nil {
		t.Fatalf("创建既有列表失败: %v", err)
	}
	plCounts, err := dst.RestorePlaylistsAppend(backup.Playlists, nil)
	if err != nil {
		t.Fatalf("播放列表恢复失败: %v", err)
	}
	if plCounts.Created != 1 {
		t.Fatalf("应新建 1 个列表，实际 %d", plCounts.Created)
	}
	summaries, _ := dst.ListPlaylists()
	if len(summaries) != 2 {
		t.Fatalf("只新建语义下应存在 2 个同名列表，实际 %d", len(summaries))
	}
	// 既有列表保持空，未被覆盖写入
	got, err := dst.GetPlaylist(existing.ID)
	if err != nil || len(got.Items) != 0 {
		t.Fatalf("既有列表不应被修改: %+v err=%v", got, err)
	}
}

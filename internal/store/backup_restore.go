package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// 本文件实现 REQ-004 的恢复写库编排。
// 覆盖式恢复在单个写事务内完成「先清空、再按备份原样写回」，
// 任一步失败整体回滚，保证半成品不会落库；单连接（SetMaxOpenConns(1)）下无写穿插。
// 时间一律解析备份中的 RFC3339 字符串并原样写回，不被 time.Now 覆盖。

// parseBackupTime 解析备份文件中的 RFC3339 时间；空串或非法值返回错误以便整体拒绝。
func parseBackupTime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, fmt.Errorf("备份中存在空时间戳")
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("备份时间戳 %q 无法解析: %w", raw, err)
	}
	return t.UTC(), nil
}

// RestoreBackup 覆盖式恢复 9 类数据（不含播放列表）。
// 播放列表的「只新建不覆盖」语义见 RestorePlaylistsAppend。
// opts 注入本机媒体库存在性判定，悬空视频/剧的条目跳过并计入 SkippedItems。
func (s *Store) RestoreBackup(data *BackupData, opts BackupRestoreOptions) (*BackupRestoreCounts, error) {
	if data == nil {
		return nil, fmt.Errorf("备份数据为空")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("开启恢复事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	counts := &BackupRestoreCounts{}

	// 先清空所有将被覆盖的表；video_tag/tags 有引用顺序，先关联后标签。
	clearTables := []string{
		"video_tag", "tags", "progress", "watch_events", "favorites",
		"watch_later", "ratings", "skip_settings", "bookmarks", "show_subscriptions",
	}
	for _, table := range clearTables {
		if _, err := tx.Exec(`DELETE FROM ` + table); err != nil {
			return nil, fmt.Errorf("清空 %s 失败: %w", table, err)
		}
	}

	if err := restoreProgress(tx, data, counts); err != nil {
		return nil, err
	}
	if err := restoreWatchEvents(tx, data, opts, counts); err != nil {
		return nil, err
	}
	if err := restoreFavorites(tx, data, opts, counts); err != nil {
		return nil, err
	}
	if err := restoreWatchLater(tx, data, opts, counts); err != nil {
		return nil, err
	}
	if err := restoreRatings(tx, data, opts, counts); err != nil {
		return nil, err
	}
	if err := restoreTags(tx, data, opts, counts); err != nil {
		return nil, err
	}
	if err := restoreSkipSettings(tx, data, opts, counts); err != nil {
		return nil, err
	}
	if err := restoreBookmarks(tx, data, opts, counts); err != nil {
		return nil, err
	}
	if err := restoreShowSubscriptions(tx, data, opts, counts); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交恢复事务失败: %w", err)
	}
	return counts, nil
}

func restoreProgress(tx *sql.Tx, data *BackupData, counts *BackupRestoreCounts) error {
	stmt, err := tx.Prepare(`INSERT INTO progress
		(video_id, position, duration, watch_time_seconds, play_count, completed, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("预写播放进度失败: %w", err)
	}
	defer stmt.Close()
	for _, p := range data.Progress {
		if p.VideoID == "" {
			continue
		}
		if _, err := stmt.Exec(p.VideoID, p.Position, p.Duration, p.WatchTimeSeconds,
			p.PlayCount, boolToInt(p.Completed), p.UpdatedAt.UTC()); err != nil {
			return fmt.Errorf("写入播放进度 %s 失败: %w", p.VideoID, err)
		}
		counts.Progress++
	}
	return nil
}

func restoreWatchEvents(tx *sql.Tx, data *BackupData, opts BackupRestoreOptions, counts *BackupRestoreCounts) error {
	stmt, err := tx.Prepare(`INSERT INTO watch_events
		(id, video_id, started_at, updated_at, watch_seconds, position, duration)
		VALUES(?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("预写观影历史失败: %w", err)
	}
	defer stmt.Close()
	for _, e := range data.WatchEvents {
		if e.VideoID == "" || !opts.videoOK(e.VideoID) {
			counts.SkippedItems++
			continue
		}
		if _, err := stmt.Exec(e.ID, e.VideoID, e.StartedAt.UTC(), e.UpdatedAt.UTC(),
			e.WatchSeconds, e.Position, e.Duration); err != nil {
			return fmt.Errorf("写入观影历史 id=%d 失败: %w", e.ID, err)
		}
		counts.WatchEvents++
	}
	return nil
}

func restoreFavorites(tx *sql.Tx, data *BackupData, opts BackupRestoreOptions, counts *BackupRestoreCounts) error {
	stmt, err := tx.Prepare(`INSERT INTO favorites(video_id, added_at) VALUES(?, ?)`)
	if err != nil {
		return fmt.Errorf("预写收藏失败: %w", err)
	}
	defer stmt.Close()
	for _, f := range data.Favorites {
		if f.VideoID == "" || !opts.videoOK(f.VideoID) {
			counts.SkippedItems++
			continue
		}
		if _, err := stmt.Exec(f.VideoID, f.AddedAt.UTC()); err != nil {
			return fmt.Errorf("写入收藏 %s 失败: %w", f.VideoID, err)
		}
		counts.Favorites++
	}
	return nil
}

func restoreWatchLater(tx *sql.Tx, data *BackupData, opts BackupRestoreOptions, counts *BackupRestoreCounts) error {
	stmt, err := tx.Prepare(`INSERT INTO watch_later(video_id, added_at) VALUES(?, ?)`)
	if err != nil {
		return fmt.Errorf("预写稍后再看失败: %w", err)
	}
	defer stmt.Close()
	for _, w := range data.WatchLater {
		if w.VideoID == "" || !opts.videoOK(w.VideoID) {
			counts.SkippedItems++
			continue
		}
		if _, err := stmt.Exec(w.VideoID, w.AddedAt.UTC()); err != nil {
			return fmt.Errorf("写入稍后再看 %s 失败: %w", w.VideoID, err)
		}
		counts.WatchLater++
	}
	return nil
}

func restoreRatings(tx *sql.Tx, data *BackupData, opts BackupRestoreOptions, counts *BackupRestoreCounts) error {
	stmt, err := tx.Prepare(`INSERT INTO ratings(video_id, stars, updated_at) VALUES(?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("预写评分失败: %w", err)
	}
	defer stmt.Close()
	for _, r := range data.Ratings {
		if r.VideoID == "" || !opts.videoOK(r.VideoID) {
			counts.SkippedItems++
			continue
		}
		if _, err := stmt.Exec(r.VideoID, r.Stars, r.UpdatedAt.UTC()); err != nil {
			return fmt.Errorf("写入评分 %s 失败: %w", r.VideoID, err)
		}
		counts.Ratings++
	}
	return nil
}

// restoreTags 先重建 tags（显式写回自增 id 与创建时间），再重建 video_tag 关联。
// 同名标签在覆盖语义下随整表清空后重建，天然不会重复；关联指向缺失视频时跳过。
func restoreTags(tx *sql.Tx, data *BackupData, opts BackupRestoreOptions, counts *BackupRestoreCounts) error {
	tagStmt, err := tx.Prepare(`INSERT INTO tags(id, name, created_at) VALUES(?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("预写标签失败: %w", err)
	}
	defer tagStmt.Close()
	// 备份标签 id -> 解析后的创建时间，供关联写入复用
	createdAtByID := make(map[int64]time.Time, len(data.Tags))
	for _, t := range data.Tags {
		if strings.TrimSpace(t.Name) == "" {
			continue
		}
		createdAt, err := parseBackupTime(t.CreatedAt)
		if err != nil {
			return fmt.Errorf("标签 %q %w", t.Name, err)
		}
		if _, err := tagStmt.Exec(t.ID, t.Name, createdAt); err != nil {
			return fmt.Errorf("写入标签 %q 失败: %w", t.Name, err)
		}
		createdAtByID[t.ID] = createdAt
		counts.Tags++
	}

	linkStmt, err := tx.Prepare(`INSERT INTO video_tag(tag_id, video_id, added_at) VALUES(?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("预写标签关联失败: %w", err)
	}
	defer linkStmt.Close()
	for _, l := range data.VideoTags {
		if l.VideoID == "" || !opts.videoOK(l.VideoID) {
			counts.SkippedItems++
			continue
		}
		addedAt, ok := createdAtByID[l.TagID]
		if !ok {
			// 关联指向的标签不在备份内，属脏关联，跳过而非报错
			counts.SkippedItems++
			continue
		}
		if _, err := linkStmt.Exec(l.TagID, l.VideoID, addedAt); err != nil {
			return fmt.Errorf("写入标签关联 tag=%d video=%s 失败: %w", l.TagID, l.VideoID, err)
		}
		counts.TagLinks++
	}
	return nil
}

func restoreSkipSettings(tx *sql.Tx, data *BackupData, opts BackupRestoreOptions, counts *BackupRestoreCounts) error {
	stmt, err := tx.Prepare(`INSERT INTO skip_settings
		(video_id, intro_seconds, outro_seconds, enabled, updated_at)
		VALUES(?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("预写跳过设置失败: %w", err)
	}
	defer stmt.Close()
	for _, sk := range data.SkipSettings {
		if sk.VideoID == "" || !opts.videoOK(sk.VideoID) {
			counts.SkippedItems++
			continue
		}
		if _, err := stmt.Exec(sk.VideoID, sk.IntroSeconds, sk.OutroSeconds,
			boolToInt(sk.Enabled), sk.UpdatedAt.UTC()); err != nil {
			return fmt.Errorf("写入跳过设置 %s 失败: %w", sk.VideoID, err)
		}
		counts.SkipSettings++
	}
	return nil
}

func restoreBookmarks(tx *sql.Tx, data *BackupData, opts BackupRestoreOptions, counts *BackupRestoreCounts) error {
	stmt, err := tx.Prepare(`INSERT INTO bookmarks
		(id, video_id, position, note, created_at) VALUES(?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("预写书签失败: %w", err)
	}
	defer stmt.Close()
	for _, b := range data.Bookmarks {
		if b.VideoID == "" || !opts.videoOK(b.VideoID) {
			counts.SkippedItems++
			continue
		}
		if _, err := stmt.Exec(b.ID, b.VideoID, b.Position, b.Note, b.CreatedAt.UTC()); err != nil {
			return fmt.Errorf("写入书签 id=%d 失败: %w", b.ID, err)
		}
		counts.Bookmarks++
	}
	return nil
}

func restoreShowSubscriptions(tx *sql.Tx, data *BackupData, opts BackupRestoreOptions, counts *BackupRestoreCounts) error {
	stmt, err := tx.Prepare(`INSERT INTO show_subscriptions
		(show_id, baseline_modtime, created_at) VALUES(?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("预写追剧订阅失败: %w", err)
	}
	defer stmt.Close()
	for _, sub := range data.ShowSubscriptions {
		if sub.ShowID == "" || !opts.showOK(sub.ShowID) {
			counts.SkippedItems++
			continue
		}
		if _, err := stmt.Exec(sub.ShowID, sub.BaselineModTime.UTC(), sub.CreatedAt.UTC()); err != nil {
			return fmt.Errorf("写入追剧订阅 %s 失败: %w", sub.ShowID, err)
		}
		counts.ShowSubscriptions++
	}
	return nil
}

// boolToInt 把布尔转成 SQLite 存的 0/1 整数。
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// RestorePlaylistsAppend 以「只新建不覆盖」语义恢复播放列表，与既有 /import/playlists 对齐。
// videoExists 判定本机媒体库存在性，悬空条目跳过；在覆盖式事务提交后单独执行。
func (s *Store) RestorePlaylistsAppend(playlists []BackupPlaylist, videoExists func(string) bool) (*PlaylistRestoreCounts, error) {
	counts := &PlaylistRestoreCounts{}
	for _, bp := range playlists {
		name := strings.TrimSpace(bp.Name)
		if name == "" {
			continue
		}
		created, err := s.CreatePlaylist(name)
		if err != nil {
			return nil, fmt.Errorf("恢复播放列表 %q 失败: %w", name, err)
		}
		videoIDs := make([]string, 0, len(bp.Items))
		for _, it := range bp.Items {
			if it.VideoID == "" {
				counts.SkippedItems++
				continue
			}
			if videoExists != nil && !videoExists(it.VideoID) {
				counts.SkippedItems++
				continue
			}
			videoIDs = append(videoIDs, it.VideoID)
		}
		added, err := s.AddPlaylistItems(created.ID, videoIDs)
		if err != nil {
			return nil, fmt.Errorf("向恢复的播放列表 %s 写入条目失败: %w", created.ID, err)
		}
		counts.Created++
		counts.AddedItems += added
		// AddPlaylistItems 内部去重可能少于入参，差额也计为跳过，保持计数自洽
		if dedupSkipped := len(videoIDs) - added; dedupSkipped > 0 {
			counts.SkippedItems += dedupSkipped
		}
	}
	return counts, nil
}

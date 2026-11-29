package store

import (
	"fmt"
	"time"
)

// 本文件实现 REQ-004 个人数据全量备份与恢复的持久化编排。
// 备份为实例级全量快照（业务表无 user_id），覆盖 10 类个人化数据；
// 显式不包含 users（账号与口令哈希）与 shares（分享外链）两张运营表。
//
// 恢复分两种语义：
//   - 覆盖式（9 类 upsert/自增表）：单事务内先清空再按备份原样写回，
//     保留备份时间戳、显式写回自增 id，全程裸 SQL（现有高层方法多为累加或强制 now，无法满足）。
//   - 只新建（playlists）：沿用既有播放列表导入契约，不改任何现有列表，独立于覆盖事务执行。

// BackupTag 是 tags 表的一行备份（含自增 id，恢复时原样写回）。
type BackupTag struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"createdAt"`
}

// BackupVideoTag 是 video_tag 关联表的一行备份，按 tag_id 引用备份内标签。
type BackupVideoTag struct {
	TagID   int64  `json:"tagId"`
	VideoID string `json:"videoId"`
	AddedAt string `json:"addedAt"`
}

// BackupPlaylistItem 是播放列表条目的备份；RelPath 由 server 层按媒体库补全，store 层留空。
type BackupPlaylistItem struct {
	VideoID   string `json:"videoId"`
	RelPath   string `json:"relPath,omitempty"`
	SortOrder int    `json:"sortOrder"`
	AddedAt   string `json:"addedAt"`
}

// BackupPlaylist 是单个播放列表的备份（不含列表 ID，恢复时重新生成，只新建不覆盖）。
type BackupPlaylist struct {
	Name      string               `json:"name"`
	CreatedAt string               `json:"createdAt"`
	UpdatedAt string               `json:"updatedAt"`
	Items     []BackupPlaylistItem `json:"items"`
}

// BackupData 是一次全量备份的内存快照，字段顺序即 10 类数据分区。
// 时间统一用 RFC3339 字符串承载，避免 DTO 与 time.Time 零值语义耦合。
type BackupData struct {
	Progress          []Progress          `json:"progress"`
	WatchEvents       []WatchEvent        `json:"watchEvents"`
	Favorites         []Favorite          `json:"favorites"`
	WatchLater        []WatchLaterItem    `json:"watchLater"`
	Ratings           []Rating            `json:"ratings"`
	Tags              []BackupTag         `json:"tags"`
	VideoTags         []BackupVideoTag    `json:"videoTags"`
	Playlists         []BackupPlaylist    `json:"playlists"`
	SkipSettings      []SkipSetting       `json:"skipSettings"`
	Bookmarks         []Bookmark          `json:"bookmarks"`
	ShowSubscriptions []ShowSubscription  `json:"showSubscriptions"`
}

// BackupRestoreCounts 汇总一次覆盖式恢复（不含播放列表）的写入计数与悬空跳过数。
type BackupRestoreCounts struct {
	Progress          int `json:"progress"`
	WatchEvents       int `json:"watchEvents"`
	Favorites         int `json:"favorites"`
	WatchLater        int `json:"watchLater"`
	Ratings           int `json:"ratings"`
	Tags              int `json:"tags"`
	TagLinks          int `json:"tagLinks"`
	Bookmarks         int `json:"bookmarks"`
	SkipSettings      int `json:"skipSettings"`
	ShowSubscriptions int `json:"showSubscriptions"`
	SkippedItems      int `json:"skippedItems"` // 因本机媒体库缺失被跳过的条目总数
}

// PlaylistRestoreCounts 汇总播放列表只新建恢复的计数，与既有导入结果口径一致。
type PlaylistRestoreCounts struct {
	Created      int `json:"created"`
	AddedItems   int `json:"addedItems"`
	SkippedItems int `json:"skippedItems"`
}

// BackupRestoreOptions 注入悬空判定回调；nil 回调表示不做存在性过滤（供 store 单测使用）。
type BackupRestoreOptions struct {
	VideoExists func(videoID string) bool
	ShowExists  func(showID string) bool
}

// videoOK 统一处理 nil 回调：未注入判定时一律视为存在。
func (o BackupRestoreOptions) videoOK(id string) bool {
	if o.VideoExists == nil {
		return true
	}
	return o.VideoExists(id)
}

func (o BackupRestoreOptions) showOK(id string) bool {
	if o.ShowExists == nil {
		return true
	}
	return o.ShowExists(id)
}

// BackupAll 读取全部 10 类个人化数据，组装成备份快照；空表对应字段为空切片。
func (s *Store) BackupAll() (*BackupData, error) {
	out := &BackupData{
		Progress:          []Progress{},
		WatchEvents:       []WatchEvent{},
		Favorites:         []Favorite{},
		WatchLater:        []WatchLaterItem{},
		Ratings:           []Rating{},
		Tags:              []BackupTag{},
		VideoTags:         []BackupVideoTag{},
		Playlists:         []BackupPlaylist{},
		SkipSettings:      []SkipSetting{},
		Bookmarks:         []Bookmark{},
		ShowSubscriptions: []ShowSubscription{},
	}

	progress, err := s.AllProgress()
	if err != nil {
		return nil, fmt.Errorf("读取播放进度失败: %w", err)
	}
	out.Progress = progress

	events, err := s.AllWatchEvents()
	if err != nil {
		return nil, fmt.Errorf("读取观影历史失败: %w", err)
	}
	out.WatchEvents = events

	favs, err := s.ListFavorites()
	if err != nil {
		return nil, fmt.Errorf("读取收藏失败: %w", err)
	}
	out.Favorites = favs

	later, err := s.ListWatchLater()
	if err != nil {
		return nil, fmt.Errorf("读取稍后再看失败: %w", err)
	}
	out.WatchLater = later

	ratingMap, err := s.RatingMap()
	if err != nil {
		return nil, fmt.Errorf("读取评分失败: %w", err)
	}
	for _, r := range ratingMap {
		out.Ratings = append(out.Ratings, r)
	}

	tags, err := s.backupTags()
	if err != nil {
		return nil, err
	}
	out.Tags = tags

	links, err := s.backupVideoTags()
	if err != nil {
		return nil, err
	}
	out.VideoTags = links

	playlists, err := s.backupPlaylists()
	if err != nil {
		return nil, err
	}
	out.Playlists = playlists

	skips, err := s.ListSkipSettings()
	if err != nil {
		return nil, fmt.Errorf("读取跳过设置失败: %w", err)
	}
	out.SkipSettings = skips

	bookmarks, err := s.ListAllBookmarks()
	if err != nil {
		return nil, fmt.Errorf("读取书签失败: %w", err)
	}
	out.Bookmarks = bookmarks

	subs, err := s.ListShowSubscriptions()
	if err != nil {
		return nil, fmt.Errorf("读取追剧订阅失败: %w", err)
	}
	out.ShowSubscriptions = subs

	// 各读取方法在空表时可能返回 nil 并覆盖初始空切片，这里对全部分区统一兜底，
	// 让导出 JSON 稳定序列化为 [] 而非 null（验收标准 #5）。
	if out.Progress == nil {
		out.Progress = []Progress{}
	}
	if out.WatchEvents == nil {
		out.WatchEvents = []WatchEvent{}
	}
	if out.Favorites == nil {
		out.Favorites = []Favorite{}
	}
	if out.WatchLater == nil {
		out.WatchLater = []WatchLaterItem{}
	}
	if out.Ratings == nil {
		out.Ratings = []Rating{}
	}
	if out.Tags == nil {
		out.Tags = []BackupTag{}
	}
	if out.VideoTags == nil {
		out.VideoTags = []BackupVideoTag{}
	}
	if out.Playlists == nil {
		out.Playlists = []BackupPlaylist{}
	}
	if out.SkipSettings == nil {
		out.SkipSettings = []SkipSetting{}
	}
	if out.Bookmarks == nil {
		out.Bookmarks = []Bookmark{}
	}
	if out.ShowSubscriptions == nil {
		out.ShowSubscriptions = []ShowSubscription{}
	}

	return out, nil
}

// backupTags 裸查 tags 全表（含自增 id 与创建时间），按 id 排序保证备份稳定。
func (s *Store) backupTags() ([]BackupTag, error) {
	rows, err := s.db.Query(`SELECT id, name, created_at FROM tags ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("读取标签失败: %w", err)
	}
	defer rows.Close()
	out := make([]BackupTag, 0)
	for rows.Next() {
		var t BackupTag
		var createdAt time.Time
		if err := rows.Scan(&t.ID, &t.Name, &createdAt); err != nil {
			return nil, err
		}
		t.CreatedAt = createdAt.UTC().Format(time.RFC3339)
		out = append(out, t)
	}
	return out, rows.Err()
}

// backupVideoTags 裸查 video_tag 全表，按标签与视频排序保证备份稳定。
func (s *Store) backupVideoTags() ([]BackupVideoTag, error) {
	rows, err := s.db.Query(`SELECT tag_id, video_id, added_at FROM video_tag ORDER BY tag_id, video_id`)
	if err != nil {
		return nil, fmt.Errorf("读取标签关联失败: %w", err)
	}
	defer rows.Close()
	out := make([]BackupVideoTag, 0)
	for rows.Next() {
		var l BackupVideoTag
		var addedAt time.Time
		if err := rows.Scan(&l.TagID, &l.VideoID, &addedAt); err != nil {
			return nil, err
		}
		l.AddedAt = addedAt.UTC().Format(time.RFC3339)
		out = append(out, l)
	}
	return out, rows.Err()
}

// backupPlaylists 通过现有摘要 + 详情接口组装播放列表备份，条目保持 sort_order 顺序。
func (s *Store) backupPlaylists() ([]BackupPlaylist, error) {
	summaries, err := s.ListPlaylists()
	if err != nil {
		return nil, fmt.Errorf("读取播放列表摘要失败: %w", err)
	}
	out := make([]BackupPlaylist, 0, len(summaries))
	for _, sm := range summaries {
		pl, err := s.GetPlaylist(sm.ID)
		if err != nil {
			return nil, fmt.Errorf("读取播放列表 %s 详情失败: %w", sm.ID, err)
		}
		if pl == nil {
			continue // 两次查询间被删除，跳过
		}
		bp := BackupPlaylist{
			Name:      pl.Name,
			CreatedAt: pl.CreatedAt.UTC().Format(time.RFC3339),
			UpdatedAt: pl.UpdatedAt.UTC().Format(time.RFC3339),
			Items:     make([]BackupPlaylistItem, 0, len(pl.Items)),
		}
		for _, it := range pl.Items {
			bp.Items = append(bp.Items, BackupPlaylistItem{
				VideoID:   it.VideoID,
				SortOrder: it.SortOrder,
				AddedAt:   it.AddedAt.UTC().Format(time.RFC3339),
			})
		}
		out = append(out, bp)
	}
	return out, nil
}

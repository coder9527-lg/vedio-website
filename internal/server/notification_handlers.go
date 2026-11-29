package server

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/media"
)

// encodeStringArray 把字符串数组编码为 JSON 文本，供内联进模板 data 属性；
// 正常输入不会失败，异常时回退空数组，保证页面始终可渲染。
func encodeStringArray(ids []string) string {
	raw, err := json.Marshal(ids)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// 通知中心各分区条数上限：硬编码常量、不做配置项，总条目 ≤ 30，不做 OFFSET 分页。
const (
	newArrivalLimit = 20 // 新片入库
	showUpdateLimit = 10 // 追剧新集
	continueLimit   = 10 // 续播未看完
)

// notifItem 是通知中心单条通知的统一视图结构，SSR 页面与只读 JSON 共用。
// 各类型只填充相关字段：追剧填 NewCount，续播填进度百分比与相对时间；零值字段在 JSON 中省略。
type notifItem struct {
	ID        string `json:"id"`       // 稳定 ID：new:<videoID> / show:<showID> / continue:<videoID>
	Type      string `json:"type"`     // new | show | continue
	Title     string `json:"title"`    // 展示标题（元信息缺失回退文件名/剧名）
	URL       string `json:"url"`      // 点击跳转地址（watch 用路径参数 /watch/{id}）
	Subtitle  string `json:"subtitle"` // 辅助说明（新片相对路径 / 追剧集数变化 / 续播进度）
	NewCount  int    `json:"newCount,omitempty"`
	Percent   int    `json:"percent,omitempty"`
	LastSeen  string `json:"lastSeen,omitempty"`
	VideoID   string `json:"videoID,omitempty"`
	ShowID    string `json:"showID,omitempty"`
	PosterSrc string `json:"posterSrc,omitempty"` // SSR 海报地址，无海报时为空由模板回退缩略图
}

// notifBundle 是三分区的聚合结果，页面与接口共用同一份装配，保证口径一致。
type notifBundle struct {
	NewArrivals []notifItem `json:"newArrivals"`
	ShowUpdates []notifItem `json:"showUpdates"`
	Continue    []notifItem `json:"continue"`
}

// Total 返回三分区条目总数，供页面与首页角标计算。
func (b *notifBundle) Total() int {
	return len(b.NewArrivals) + len(b.ShowUpdates) + len(b.Continue)
}

// AllIDs 返回全部通知稳定 ID，供首页内联注入后由前端按本地已读计算角标。
func (b *notifBundle) AllIDs() []string {
	ids := make([]string, 0, b.Total())
	for _, it := range b.NewArrivals {
		ids = append(ids, it.ID)
	}
	for _, it := range b.ShowUpdates {
		ids = append(ids, it.ID)
	}
	for _, it := range b.Continue {
		ids = append(ids, it.ID)
	}
	return ids
}

// buildNotifications 实时聚合三类通知，全部请求时现算、不落库、无后台任务。
// 新片只依赖内存媒体库（零数据库可用）；追剧、续播依赖 SQLite，仅在 storeEnabled 时装配。
func (s *Server) buildNotifications(now time.Time) (*notifBundle, error) {
	b := &notifBundle{
		NewArrivals: s.buildNewArrivalNotifications(now),
	}
	if !s.storeEnabled() {
		return b, nil
	}

	shows, err := s.buildShowUpdateNotifications()
	if err != nil {
		return nil, err
	}
	b.ShowUpdates = shows

	cont, err := s.buildContinueNotifications(now)
	if err != nil {
		return nil, err
	}
	b.Continue = cont
	return b, nil
}

// buildNewArrivalNotifications 复用 isNewArrival 口径（近 30 天 ModTime 窗口），
// 与 /new 页同源；按 newest 倒序取前 newArrivalLimit 条。
func (s *Server) buildNewArrivalNotifications(now time.Time) []notifItem {
	videos := s.library.Query(media.Query{Sort: "newest"})
	items := make([]notifItem, 0, newArrivalLimit)
	for _, v := range videos {
		if !isNewArrival(v, now) {
			continue
		}
		title := v.Name
		if md := s.library.Metadata(v.ID); md != nil && md.Title != "" {
			title = md.Title
		}
		items = append(items, notifItem{
			ID:       "new:" + v.ID,
			Type:     "new",
			Title:    title,
			URL:      "/watch/" + v.ID,
			Subtitle: v.RelPath,
			VideoID:  v.ID,
		})
		if len(items) >= newArrivalLimit {
			break
		}
	}
	return items
}

// buildShowUpdateNotifications 复用 buildMyShowCards（含 NewCount 现算与悬空订阅惰性清理），
// 仅保留 NewCount>0 的订阅剧并取前 showUpdateLimit 条，不在通知中心另立更新判定。
func (s *Server) buildShowUpdateNotifications() ([]notifItem, error) {
	cards, err := s.buildMyShowCards()
	if err != nil {
		return nil, err
	}
	items := make([]notifItem, 0, showUpdateLimit)
	for _, c := range cards {
		if c.NewCount <= 0 {
			continue
		}
		items = append(items, notifItem{
			ID:        "show:" + c.ShowID,
			Type:      "show",
			Title:     c.Title,
			URL:       "/shows/" + c.ShowID,
			Subtitle:  "新增 " + itoa(c.NewCount) + " 集",
			NewCount:  c.NewCount,
			ShowID:    c.ShowID,
			PosterSrc: s.notifPosterSrc(c.PosterVideoID),
		})
		if len(items) >= showUpdateLimit {
			break
		}
	}
	return items, nil
}

// buildContinueNotifications 严格沿用 /continue 页口径：RecentProgress 倒序 +
// hasProgressValue 过滤（位置 >5s 且未到 95%）+ 悬空视频跳过，取前 continueLimit 条。
func (s *Server) buildContinueNotifications(now time.Time) ([]notifItem, error) {
	recent, err := s.store.RecentProgress(continueFetchLimit)
	if err != nil {
		return nil, err
	}
	items := make([]notifItem, 0, continueLimit)
	for _, p := range recent {
		if !hasProgressValue(p.Position, p.Duration) {
			continue
		}
		v, ok := s.library.Get(p.VideoID)
		if !ok {
			continue // 视频文件已删除，悬空进度跳过
		}
		title := v.Name
		if md := s.library.Metadata(p.VideoID); md != nil && md.Title != "" {
			title = md.Title
		}
		items = append(items, notifItem{
			ID:        "continue:" + p.VideoID,
			Type:      "continue",
			Title:     title,
			URL:       "/watch/" + p.VideoID,
			Subtitle:  "已看 " + itoa(progressPercentOf(p.Position, p.Duration)) + "%",
			Percent:   progressPercentOf(p.Position, p.Duration),
			LastSeen:  humanizeAgo(now, p.UpdatedAt),
			VideoID:   p.VideoID,
			PosterSrc: s.notifPosterSrc(p.VideoID),
		})
		if len(items) >= continueLimit {
			break
		}
	}
	return items, nil
}

// notifPosterSrc 返回视频海报的 SSR 地址；无本地海报时返回空串，由模板回退到缩略图。
func (s *Server) notifPosterSrc(videoID string) string {
	if videoID == "" {
		return ""
	}
	if md := s.library.Metadata(videoID); md != nil && md.PosterPath != "" {
		return "/artwork/" + videoID + "/poster"
	}
	return ""
}

// notificationsPageData 是通知中心页面模板数据。
type notificationsPageData struct {
	basePage
	StoreOn bool
	Bundle  *notifBundle
	// NotifIDsJSON 是全部通知 ID 的 JSON 字符串，内联进 data 属性供首页/本页前端本地已读比对。
	NotifIDsJSON string
}

// handleNotificationsPage 渲染只读通知中心 SSR 页。
// 零数据库时仍返回 200，仅渲染新片分区（纯文件系统数据），追剧/续播分区不渲染。
func (s *Server) handleNotificationsPage(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	bundle, err := s.buildNotifications(now)
	if err != nil {
		http.Error(w, "读取通知中心失败", http.StatusInternalServerError)
		return
	}
	s.render(w, "notifications.html", notificationsPageData{
		basePage:     basePage{Title: "通知中心", AuthEnabled: s.authEnabled()},
		StoreOn:      s.storeEnabled(),
		Bundle:       bundle,
		NotifIDsJSON: encodeStringArray(bundle.AllIDs()),
	})
}

// handleNotificationsAPI 返回只读通知 JSON；未启用持久化时按 requireStore 范式返回 503。
func (s *Server) handleNotificationsAPI(w http.ResponseWriter, r *http.Request) {
	if !s.requireStore(w) {
		return
	}
	bundle, err := s.buildNotifications(time.Now())
	if err != nil {
		http.Error(w, "读取通知中心失败", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total":       bundle.Total(),
		"newArrivals": bundle.NewArrivals,
		"showUpdates": bundle.ShowUpdates,
		"continue":    bundle.Continue,
	})
}

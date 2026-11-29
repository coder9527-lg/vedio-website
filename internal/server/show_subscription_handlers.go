package server

import (
	"log"
	"net/http"
	"sort"
	"time"
)

// myShowCard 是「我的追剧」页/接口的单张卡片：剧集数据 + 订阅基线 + 实时新集计数。
type myShowCard struct {
	ShowID        string
	Title         string
	PosterVideoID string
	EpisodeCount  int
	NewCount      int       // 订阅基线之后新增的成员视频数
	SubscribedAt  time.Time // 订阅时间，次级排序与展示用
}

// buildMyShowCards 读取全部订阅并结合内存剧集实时计算更新状态。
// 已从媒体库删除的剧集其订阅成为悬空数据，收集后惰性清理；其余按新集数降序、订阅时间降序排列。
func (s *Server) buildMyShowCards() ([]myShowCard, error) {
	subs, err := s.store.ListShowSubscriptions()
	if err != nil {
		return nil, err
	}
	cards := make([]myShowCard, 0, len(subs))
	var orphanIDs []string
	for _, sub := range subs {
		show, ok := s.library.GetShow(sub.ShowID)
		if !ok {
			orphanIDs = append(orphanIDs, sub.ShowID)
			continue
		}
		newCount := 0
		for vid := range s.library.ShowVideos(show.ID) {
			if v, ok := s.library.Get(vid); ok && v.ModTime.After(sub.BaselineModTime) {
				newCount++
			}
		}
		cards = append(cards, myShowCard{
			ShowID:        show.ID,
			Title:         show.Title,
			PosterVideoID: show.PosterVideoID,
			EpisodeCount:  show.EpisodeCount,
			NewCount:      newCount,
			SubscribedAt:  sub.CreatedAt,
		})
	}
	if len(orphanIDs) > 0 {
		if err := s.store.RemoveShowSubscriptionsByIDs(orphanIDs); err != nil {
			log.Printf("清理悬空追剧订阅失败: %v", err)
		}
	}
	// 有更新的沉顶：新集数降序，其次按订阅时间降序
	sort.SliceStable(cards, func(i, j int) bool {
		if cards[i].NewCount != cards[j].NewCount {
			return cards[i].NewCount > cards[j].NewCount
		}
		return cards[i].SubscribedAt.After(cards[j].SubscribedAt)
	})
	return cards, nil
}

// handleShowSubscribe 订阅剧集（幂等）；基线取该剧当前最新集 ModTime。
func (s *Server) handleShowSubscribe(w http.ResponseWriter, r *http.Request) {
	if !s.requireStore(w) {
		return
	}
	id := r.PathValue("id")
	show, ok := s.library.GetShow(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "show not found"})
		return
	}
	if err := s.store.AddShowSubscription(show.ID, show.LatestModTime); err != nil {
		http.Error(w, "订阅剧集失败", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"subscribed": true})
}

// handleShowUnsubscribe 取消订阅（幂等）。
func (s *Server) handleShowUnsubscribe(w http.ResponseWriter, r *http.Request) {
	if !s.requireStore(w) {
		return
	}
	id := r.PathValue("id")
	if _, ok := s.library.GetShow(id); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "show not found"})
		return
	}
	if err := s.store.RemoveShowSubscription(id); err != nil {
		http.Error(w, "取消订阅失败", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"subscribed": false})
}

// handleShowSubscribeStatus 查询单部剧的订阅状态，供剧集详情页按钮初始化。
func (s *Server) handleShowSubscribeStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireStore(w) {
		return
	}
	id := r.PathValue("id")
	if _, ok := s.library.GetShow(id); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "show not found"})
		return
	}
	subscribed, err := s.store.IsShowSubscribed(id)
	if err != nil {
		http.Error(w, "读取订阅状态失败", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"subscribed": subscribed})
}

// handleMyShowsAPIGet 返回追剧清单 JSON（含每部剧实时新集计数），供前端与测试使用。
func (s *Server) handleMyShowsAPIGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireStore(w) {
		return
	}
	cards, err := s.buildMyShowCards()
	if err != nil {
		http.Error(w, "读取追剧清单失败", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(cards), "shows": cards})
}

// myShowsPageData 是「我的追剧」独立页面的模板数据。
type myShowsPageData struct {
	basePage
	StoreOn bool
	Cards   []myShowCard
}

// handleMyShowsPage 渲染「我的追剧」SSR 页面；未启用持久化时 302 回首页（与稍后再看降级一致）。
func (s *Server) handleMyShowsPage(w http.ResponseWriter, r *http.Request) {
	if !s.storeEnabled() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	cards, err := s.buildMyShowCards()
	if err != nil {
		http.Error(w, "读取追剧清单失败", http.StatusInternalServerError)
		return
	}
	s.renderWithUser(w, r, "my_shows.html", &myShowsPageData{
		basePage: basePage{Title: "我的追剧", AuthEnabled: s.authEnabled()},
		StoreOn:  true,
		Cards:    cards,
	})
}

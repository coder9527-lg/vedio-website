package server

import (
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// tagCloudItem 是标签云中的一个标签：名称、在库视频数、跳转链接与字号档位。
// 字号在 handler 预计算成 CSS 值，模板不做算术（沿用全站"handler 预格式化"范式）。
type tagCloudItem struct {
	Name     string
	Count    int
	URL      string
	Size     string // lg | md | sm，供测试断言
	FontSize string // 内联 font-size，避免新增 CSS 文件
}

// tagsPageData 是标签总览页的模板数据。
type tagsPageData struct {
	basePage
	StoreOn bool
	HasTags bool
	Tags    []tagCloudItem
}

// handleTagsPage 渲染只读标签总览（标签云 + 按标签统计）。
// 未启用持久化时渲染空态而非 503（页面而非 API），与 /stats 同范式。
func (s *Server) handleTagsPage(w http.ResponseWriter, r *http.Request) {
	data := tagsPageData{
		basePage: basePage{Title: "标签", AuthEnabled: s.authEnabled()},
		StoreOn:  s.storeEnabled(),
	}
	if !s.storeEnabled() {
		s.renderWithUser(w, r, "tags.html", &data)
		return
	}
	data.Tags = s.buildTagCloud()
	data.HasTags = len(data.Tags) > 0
	s.renderWithUser(w, r, "tags.html", &data)
}

// buildTagCloud 汇总全部标签及其在库视频数。
// 标签清单取自 ListTags（保证 0 计数标签也能展示），计数用 VideoTagsMap 与媒体库求交，
// 因此悬空关联不计入，与点击后结果页可见的条数一致。
func (s *Server) buildTagCloud() []tagCloudItem {
	tags, err := s.store.ListTags()
	if err != nil {
		log.Printf("读取标签列表失败: %v", err)
		return nil
	}
	if len(tags) == 0 {
		return nil
	}
	videoTags, err := s.store.VideoTagsMap()
	if err != nil {
		log.Printf("读取视频标签映射失败: %v", err)
		return nil
	}

	counts := make(map[int64]int, len(tags))
	for _, v := range s.library.List() {
		for _, tg := range videoTags[v.ID] {
			counts[tg.ID]++
		}
	}

	items := make([]tagCloudItem, 0, len(tags))
	maxCount := 0
	for _, tg := range tags {
		count := counts[tg.ID]
		if count > maxCount {
			maxCount = count
		}
		items = append(items, tagCloudItem{
			Name:  tg.Name,
			Count: count,
			URL:   "/smart/tag?name=" + url.QueryEscape(tg.Name),
		})
	}

	// 计数降序 → 名称（大小写不敏感）升序；ListTags 已按名称/ID 排序，稳定排序保留同名兜底。
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Count != items[j].Count {
			return items[i].Count > items[j].Count
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	for i := range items {
		items[i].Size, items[i].FontSize = tagCloudSize(items[i].Count, maxCount)
	}
	return items
}

// tagCloudSize 按「该标签计数 ÷ 最大计数」三等分返回字号档位与内联字号。
// maxCount <= 0（全部为 0）时统一最小档，避免除零。
func tagCloudSize(count, maxCount int) (size, fontSize string) {
	if maxCount <= 0 {
		return "sm", "0.95rem"
	}
	ratio := float64(count) / float64(maxCount)
	switch {
	case ratio >= 2.0/3.0:
		return "lg", "1.45rem"
	case ratio >= 1.0/3.0:
		return "md", "1.15rem"
	default:
		return "sm", "0.95rem"
	}
}

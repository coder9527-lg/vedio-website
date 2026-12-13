package server

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/coder9527-lg/vedio-website/internal/media"
	"github.com/coder9527-lg/vedio-website/internal/store"
)

// REQ-009 高级筛选的硬编码边界（包内常量，不开放为配置项）。
const (
	searchMaxTags    = 5       // 多标签 AND 最多参与的条件数，防止 URL 滥用导致逐标签求交集
	searchMinYear    = 1900    // 年份区间下界
	searchMaxYear    = 2100    // 年份区间上界
	searchMaxRuntime = 24 * 60 // 片长区间上界（分钟），超过视为非法
)

// searchAdvanced 是搜索页高级筛选的规整结果，0 值统一表示「不限」。
type searchAdvanced struct {
	StarFrom   int      // 个人评分下限（1-5），0 = 不限
	YearFrom   int      // 年份区间下界，0 = 不限
	YearTo     int      // 年份区间上界，0 = 不限
	MinRuntime int      // 片长区间下界（分钟），0 = 不限
	MaxRuntime int      // 片长区间上界（分钟），0 = 不限
	Tags       []string // 多标签 AND 条件，至多 searchMaxTags 个
}

// active 返回生效的条件组数（评分/年份/片长/标签各算一组）。
func (a searchAdvanced) active() int {
	n := 0
	if a.StarFrom > 0 {
		n++
	}
	if a.YearFrom > 0 || a.YearTo > 0 {
		n++
	}
	if a.MinRuntime > 0 || a.MaxRuntime > 0 {
		n++
	}
	if len(a.Tags) > 0 {
		n++
	}
	return n
}

// parseSearchInt 解析整型筛选参数：空白、非数字或越界一律返回 0（不限）。
// 沿用 allowedSorts 白名单「非法值静默回退」的风格，不向用户报错。
func parseSearchInt(raw string, min, max int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < min || n > max {
		return 0
	}
	return n
}

// parseSearchAdvanced 把查询串规整为高级筛选条件；两端均有效但反向时自动交换。
func parseSearchAdvanced(q url.Values) searchAdvanced {
	adv := searchAdvanced{
		StarFrom:   parseSearchInt(q.Get("starFrom"), 1, 5),
		YearFrom:   parseSearchInt(q.Get("yearFrom"), searchMinYear, searchMaxYear),
		YearTo:     parseSearchInt(q.Get("yearTo"), searchMinYear, searchMaxYear),
		MinRuntime: parseSearchInt(q.Get("minRuntime"), 1, searchMaxRuntime),
		MaxRuntime: parseSearchInt(q.Get("maxRuntime"), 1, searchMaxRuntime),
		Tags:       parseSearchTags(q["tags"]),
	}
	if adv.YearFrom > 0 && adv.YearTo > 0 && adv.YearFrom > adv.YearTo {
		adv.YearFrom, adv.YearTo = adv.YearTo, adv.YearFrom
	}
	if adv.MinRuntime > 0 && adv.MaxRuntime > 0 && adv.MinRuntime > adv.MaxRuntime {
		adv.MinRuntime, adv.MaxRuntime = adv.MaxRuntime, adv.MinRuntime
	}
	return adv
}

// parseSearchTags 同时支持重复参数（tags=a&tags=b）与逗号分隔（tags=a,b），
// 逐项去空白、去重并截断到上限。
func parseSearchTags(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		for _, name := range strings.Split(item, ",") {
			name = strings.TrimSpace(name)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
			if len(out) >= searchMaxTags {
				return out
			}
		}
	}
	return out
}

// matchAdvanced 判断视频是否满足全部高级条件（AND）。
// md 允许为 nil：年份/片长条件在无元信息或字段不可解析时直接排除该视频。
func (a searchAdvanced) matchAdvanced(v *media.Video, md *media.Metadata, state videoState, tagSets []map[string]bool) bool {
	if a.StarFrom > 0 {
		rt, ok := state.Ratings[v.ID]
		if !ok || rt.Stars < a.StarFrom {
			return false
		}
	}
	if a.YearFrom > 0 || a.YearTo > 0 {
		year, ok := md.YearInt() // nil 接收者安全返回 (0,false)
		if !ok {
			return false
		}
		if a.YearFrom > 0 && year < a.YearFrom {
			return false
		}
		if a.YearTo > 0 && year > a.YearTo {
			return false
		}
	}
	if a.MinRuntime > 0 || a.MaxRuntime > 0 {
		if md == nil || md.Runtime <= 0 {
			return false
		}
		if a.MinRuntime > 0 && md.Runtime < a.MinRuntime {
			return false
		}
		if a.MaxRuntime > 0 && md.Runtime > a.MaxRuntime {
			return false
		}
	}
	for _, set := range tagSets {
		if !set[v.ID] {
			return false
		}
	}
	return true
}

// intParam 把 0 值（不限）转成空串，避免把无关的 0 写进筛选快照 URL。
func intParam(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// searchData 是全局搜索页的视图模型：平铺展示命中的视频卡片，不做剧集折叠。
type searchData struct {
	basePage
	Query    string
	Videos   []*media.Video
	Metadata map[string]*media.Metadata
	State    videoState
	StoreOn  bool
	Count    int

	// 筛选状态（与首页六元组同口径，搜索页取 sort/type/genre/tag 四元 + REQ-009 高级条件）
	Sort        string
	Type        string // all | movie | show（show 不过滤折叠，仅排除非剧集成员）
	Genre       string
	Tag         string
	Genres      []string
	Tags        []store.Tag
	Params      map[string]string // 当前筛选条件快照（含 q），供 searchURL 保持条件正交
	ShowFilters bool              // 有关键字或任一高级条件时展示筛选区与结果

	// REQ-009 高级筛选状态（供表单回填）
	StarFrom       int
	YearFrom       int
	YearTo         int
	MinRuntime     int
	MaxRuntime     int
	SelectedTags   []string
	SelectedTagSet map[string]bool
	AdvancedCount  int // 生效的条件组数
	TagsJoined     string
}

// handleSearch 渲染独立搜索页。无关键字且无高级条件时只显示引导空态，不查库、不展示筛选条。
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	keyword := strings.TrimSpace(q.Get("q"))
	sortVal := q.Get("sort")
	if !allowedSorts[sortVal] {
		sortVal = ""
	}
	typeFilter := normalizeTypeFilter(q.Get("type"))
	genre := strings.TrimSpace(q.Get("genre"))
	tag := strings.TrimSpace(q.Get("tag"))

	state := s.loadVideoState()
	adv := parseSearchAdvanced(q)

	// 无持久化时评分与多标签组合没有数据来源，按「不限」忽略（与既有单 tag 同口径）
	if !s.storeEnabled() {
		adv.StarFrom = 0
		adv.Tags = nil
	}
	// 多标签组合优先于单个 tag，避免两个入口同时生效导致口径混淆
	if len(adv.Tags) > 0 {
		tag = ""
	}

	selectedTagSet := make(map[string]bool, len(adv.Tags))
	for _, name := range adv.Tags {
		selectedTagSet[name] = true
	}

	showFilters := keyword != "" || adv.active() > 0
	data := searchData{
		basePage:       basePage{Title: "搜索", AuthEnabled: s.authEnabled()},
		Query:          keyword,
		Metadata:       map[string]*media.Metadata{},
		State:          state,
		StoreOn:        s.storeEnabled(),
		Sort:           sortVal,
		Type:           typeFilter,
		Genre:          genre,
		Tag:            tag,
		ShowFilters:    showFilters,
		StarFrom:       adv.StarFrom,
		YearFrom:       adv.YearFrom,
		YearTo:         adv.YearTo,
		MinRuntime:     adv.MinRuntime,
		MaxRuntime:     adv.MaxRuntime,
		SelectedTags:   adv.Tags,
		SelectedTagSet: selectedTagSet,
		AdvancedCount:  adv.active(),
		TagsJoined:     strings.Join(adv.Tags, ","),
		Params: map[string]string{
			"q":          keyword,
			"sort":       sortVal,
			"type":       typeFilter,
			"genre":      genre,
			"tag":        tag,
			"tags":       strings.Join(adv.Tags, ","),
			"starFrom":   intParam(adv.StarFrom),
			"yearFrom":   intParam(adv.YearFrom),
			"yearTo":     intParam(adv.YearTo),
			"minRuntime": intParam(adv.MinRuntime),
			"maxRuntime": intParam(adv.MaxRuntime),
		},
	}

	if showFilters {
		query := media.Query{Keyword: keyword, Sort: sortVal, Genre: genre}

		// 标签筛选：与首页同口径，TagOn 时标签名不存在也强制零结果；仅持久化开启时生效
		if s.storeEnabled() && tag != "" {
			query.TagOn = true
			query.TagIDs = map[string]bool{}
			if tg, err := s.store.TagByName(tag); err == nil && tg != nil {
				if set, err := s.store.TagVideoSet(tg.ID); err == nil {
					query.TagIDs = set
				}
			}
		}

		videos := s.library.Query(query)
		// 类型过滤在查询结果上做内存收敛：电影排除剧集成员，剧集只保留剧集成员（搜索页不折叠剧集）
		if typeFilter != "all" {
			filtered := videos[:0:0]
			for _, v := range videos {
				_, isEp := s.library.ShowIDOf(v.ID)
				if typeFilter == "movie" && !isEp {
					filtered = append(filtered, v)
				} else if typeFilter == "show" && isEp {
					filtered = append(filtered, v)
				}
			}
			videos = filtered
		}
		// REQ-009：高级条件在已排序结果上后置收敛，不重排，保持 sort 语义
		if adv.active() > 0 {
			videos = s.filterAdvanced(videos, adv, state)
		}

		data.Videos = videos
		data.Count = len(videos)
		for _, v := range videos {
			if md := s.library.Metadata(v.ID); md != nil {
				data.Metadata[v.ID] = md
			}
		}
		data.Genres = s.library.AllGenres()
		if s.storeEnabled() {
			data.Tags, _ = s.store.ListTags()
		}
	}

	s.render(w, "search.html", data)
}

// filterAdvanced 在查询结果上应用评分/年份/片长/多标签 AND 条件。
// 任一标签不存在或查询失败时返回 nil（零结果），不静默回退为全量。
func (s *Server) filterAdvanced(videos []*media.Video, adv searchAdvanced, state videoState) []*media.Video {
	tagSets := make([]map[string]bool, 0, len(adv.Tags))
	for _, name := range adv.Tags {
		tg, err := s.store.TagByName(name)
		if err != nil || tg == nil {
			return nil
		}
		set, err := s.store.TagVideoSet(tg.ID)
		if err != nil {
			return nil
		}
		tagSets = append(tagSets, set)
	}

	out := videos[:0:0]
	for _, v := range videos {
		if adv.matchAdvanced(v, s.library.Metadata(v.ID), state, tagSets) {
			out = append(out, v)
		}
	}
	return out
}

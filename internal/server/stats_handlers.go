package server

import (
	"log"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/store"
)

// statsShelfSize 限制统计页每个横向行的卡片数量，与首页 shelfSize 同值。
const statsShelfSize = 12

// 分布区展示条数上限。
const (
	maxGenreDist = 8
	maxYearDist  = 10
)

// distItem 是类型/年份分布中的一行：名称、视频数、相对最大计数的占比（0-100）。
type distItem struct {
	Name    string
	Count   int
	Percent int
}

// statsData 是观影统计页的模板数据。
type statsData struct {
	basePage
	StoreOn        bool
	Stats          store.WatchStats
	Genres         []distItem
	Years          []distItem
	RecentCards    []shelfCard
	CompletedCards []shelfCard
	TrendDays      []trendDay   // 近 30 天滚动日趋势
	WeekdayHeat    []heatCell2D // 星期×时段观看偏好（7 行 × 4 列，周一为首行）
	RatingDist     []distItem   // 1–5 星评分分布（5★→1★ 降序）
	HasTrend       bool         // 近 30 天内是否存在有效观看事件
	HasRating      bool         // 是否存在任意评分

	// REQ-011 观影足迹：人物 Top / 单次观影时长分布 / 往年今日
	Directors    []personStat
	Actors       []personStat
	HasPersons   bool
	SessionDist  []sessionBucket
	HasSessions  bool
	OnThisDay    []onThisDayItem
	HasOnThisDay bool
}

// trendWindowDays 是近 30 天滚动趋势的固定窗口长度（今天-29 … 今天）。
const trendWindowDays = 30

// trendDay 是滚动趋势中的一个自然日桶，Label 已在 handler 预格式化（模板无日期函数）。
type trendDay struct {
	Label   string  // 如 "11-22 周六"
	Seconds float64 // 当天累计观看秒数
	Percent float64 // 相对窗口内最活跃日的百分比 0–100
}

// heatSlotCount 是星期×时段热力的时段桶数：凌晨/上午/下午/晚间。
const heatSlotCount = 4

// heatCell2D 是星期×时段热力中的一个单元格。
type heatCell2D struct {
	Weekday string  // 行标签：周一…周日
	Slot    string  // 列标签：凌晨/上午/下午/晚间
	Seconds float64 // 该格累计观看秒数
	Level   int     // 色档 0–4，对应 .heat-lv0…lv4
}

// 热力色档按矩阵内最大累计秒数归一后的百分比（左闭右开）映射，
// 保证任意数据量下都呈现相对强弱；阈值为具名常量以便测试锁定边界。
const (
	heatLevel2Pct = 25.0 // [25%,50%) → lv2
	heatLevel3Pct = 50.0 // [50%,75%) → lv3
	heatLevel4Pct = 75.0 // [75%,100%] → lv4
	heatFullPct   = 100.0
)

// heatSlotNames 与 heatSlotOf 的小时分段（本地时间，左闭右开）一一对应。
var heatSlotNames = []string{"凌晨", "上午", "下午", "晚间"}

// heatWeekdayNames 以周一为首行排列。
var heatWeekdayNames = []string{"周一", "周二", "周三", "周四", "周五", "周六", "周日"}

// handleStats 渲染观影统计仪表盘。未启用持久化时渲染空态而非 503（页面而非 API）。
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	data := statsData{
		basePage: basePage{Title: "观影统计", AuthEnabled: s.authEnabled()},
		StoreOn:  s.storeEnabled(),
	}
	if !s.storeEnabled() {
		s.renderWithUser(w, r, "stats.html", &data)
		return
	}

	// 顶部聚合数字：查询失败时记录日志并按零值继续，避免整页 500
	stats, err := s.store.WatchStats()
	if err != nil {
		log.Printf("读取观影统计失败: %v", err)
	}
	data.Stats = stats

	data.RecentCards = s.buildStatsShelf(s.recentProgressIDs())
	data.CompletedCards = s.buildStatsShelf(s.completedProgressIDs())
	data.Genres, data.Years = s.buildDistribution()

	// REQ-008：时间趋势 / 星期×时段偏好 / 评分分布，全部请求时只读内存聚合，
	// 查询失败仅记日志按零值/空态渲染，与上面既有分区的容错策略保持一致。
	events, err := s.store.AllWatchEvents()
	if err != nil {
		log.Printf("读取观看历史事件失败: %v", err)
	}
	// 单次请求内统一"今天"，避免跨零点时趋势与往年今日取到不同日期
	now := time.Now()
	data.TrendDays, data.HasTrend = s.buildTrendDays(events, now)
	data.WeekdayHeat = s.buildWeekdayHeat(events)

	ratings, err := s.store.RatingMap()
	if err != nil {
		log.Printf("读取评分分布失败: %v", err)
	}
	data.RatingDist, data.HasRating = buildRatingDistribution(ratings)

	// REQ-011：人物观看 Top / 单次观影时长分布 / 往年今日，同样请求时只读内存聚合
	data.Directors, data.Actors = s.buildPersonTop(events)
	data.HasPersons = len(data.Directors)+len(data.Actors) > 0
	data.SessionDist, data.HasSessions = s.buildSessionDistribution(events)
	data.OnThisDay, data.HasOnThisDay = s.buildOnThisDay(events, now)

	s.renderWithUser(w, r, "stats.html", &data)
}

// recentProgressIDs 取最近观看的进度记录，悬空视频由 buildStatsShelf 跳过。
func (s *Server) recentProgressIDs() []store.Progress {
	list, err := s.store.RecentProgress(statsShelfSize)
	if err != nil {
		log.Printf("读取最近观看失败: %v", err)
		return nil
	}
	return list
}

// completedProgressIDs 取已看完的进度记录。
func (s *Server) completedProgressIDs() []store.Progress {
	list, err := s.store.CompletedProgress(statsShelfSize)
	if err != nil {
		log.Printf("读取已看完失败: %v", err)
		return nil
	}
	return list
}

// buildStatsShelf 把一组进度记录组装成横向行卡片，跳过已从媒体库删除的悬空 ID。
func (s *Server) buildStatsShelf(list []store.Progress) []shelfCard {
	cards := make([]shelfCard, 0, len(list))
	for _, p := range list {
		v, ok := s.library.Get(p.VideoID)
		if !ok {
			continue
		}
		cards = append(cards, shelfCard{
			Video:    v,
			Progress: p,
			Metadata: s.library.Metadata(v.ID),
		})
	}
	return cards
}

// buildDistribution 基于全部进度记录与内存库元信息，统计最常看类型与年份分布。
// 无元信息的视频不参与（与 library.AllGenres 口径一致）。
func (s *Server) buildDistribution() (genres []distItem, years []distItem) {
	progressMap, err := s.store.ProgressMap()
	if err != nil {
		log.Printf("读取进度映射失败: %v", err)
		return nil, nil
	}
	genreCount := map[string]int{}
	yearCount := map[string]int{}
	for videoID := range progressMap {
		md := s.library.Metadata(videoID)
		if md == nil {
			continue
		}
		for _, g := range md.Genres {
			g = strings.TrimSpace(g)
			if g != "" {
				genreCount[g]++
			}
		}
		if y := strings.TrimSpace(md.Year); y != "" {
			yearCount[y]++
		}
	}
	genres = buildDistItems(genreCount, maxGenreDist, func(keys []string) {
		sort.Slice(keys, func(i, j int) bool {
			if genreCount[keys[i]] != genreCount[keys[j]] {
				return genreCount[keys[i]] > genreCount[keys[j]] // 计数降序
			}
			return keys[i] < keys[j] // 同数次按名称升序，保证确定性
		})
	})
	years = buildDistItems(yearCount, maxYearDist, func(keys []string) {
		sort.Sort(sort.Reverse(sort.StringSlice(keys))) // 年份字符串降序：近 → 远
	})
	return genres, years
}

// buildDistItems 把计数 map 按给定键排序后截取前 limit 条，并换算相对最大值的占比。
func buildDistItems(count map[string]int, limit int, sortKeys func([]string)) []distItem {
	keys := make([]string, 0, len(count))
	for k := range count {
		keys = append(keys, k)
	}
	sortKeys(keys)
	if len(keys) > limit {
		keys = keys[:limit]
	}
	max := 0
	for _, k := range keys {
		if count[k] > max {
			max = count[k]
		}
	}
	items := make([]distItem, 0, len(keys))
	for _, k := range keys {
		pct := 0
		if max > 0 {
			pct = int(math.Round(float64(count[k]) * 100 / float64(max)))
		}
		items = append(items, distItem{Name: k, Count: count[k], Percent: pct})
	}
	return items
}

// shortWeekday 把 Go 的 Weekday 转成中文短星期（周日…周六），用于趋势日桶标签。
var shortWeekday = []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

// buildTrendDays 计算近 30 天（今天-29 … 今天，本地自然日）滚动观看趋势。
// 复用 watch_events 会话事件并在内存按本地日期分桶（与 /review 同范式，禁止 SQL 截日期）；
// 悬空视频事件不计入。返回固定长度 30 的日桶（无活动补零桶）与窗口内是否有有效观看。
func (s *Server) buildTrendDays(events []store.WatchEvent, now time.Time) ([]trendDay, bool) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	first := today.AddDate(0, 0, -(trendWindowDays - 1)) // 窗口左端点（含）

	// 按 "2006-01-02" 累计本地日秒数，避免直接做日期除法在跨月/跨年时出错。
	daySeconds := make(map[string]float64, trendWindowDays)
	var total float64
	for _, ev := range events {
		if _, ok := s.library.Get(ev.VideoID); !ok {
			continue // 悬空事件与 /review、buildStatsShelf 同口径跳过
		}
		local := ev.StartedAt.Local()
		if local.Before(first) {
			continue // 早于最近 30 天窗口
		}
		day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location())
		if day.After(today) {
			continue // 防御性：忽略异常未来时间
		}
		key := day.Format("2006-01-02")
		daySeconds[key] += ev.WatchSeconds
		total += ev.WatchSeconds
	}

	// 求窗口内最活跃日秒数，作为条形百分比分母；为 0 时统一 0%，避免除零。
	var maxSeconds float64
	for _, sec := range daySeconds {
		if sec > maxSeconds {
			maxSeconds = sec
		}
	}

	days := make([]trendDay, 0, trendWindowDays)
	for i := 0; i < trendWindowDays; i++ {
		d := first.AddDate(0, 0, i)
		sec := daySeconds[d.Format("2006-01-02")]
		var pct float64
		if maxSeconds > 0 {
			pct = sec / maxSeconds * 100
		}
		days = append(days, trendDay{
			Label:   d.Format("01-02") + " " + shortWeekday[int(d.Weekday())],
			Seconds: sec,
			Percent: pct,
		})
	}
	return days, total > 0
}

// heatSlotOf 把本地小时映射到 4 个时段桶下标：凌晨[0,6) 上午[6,12) 下午[12,18) 晚间[18,24)。
func heatSlotOf(hour int) int {
	if hour < 0 || hour > 23 {
		return 0
	}
	return hour / 6
}

// buildWeekdayHeat 把全部观看事件按本地星期（周一为首行）× 4 时段聚合成 7×4 热力矩阵。
// 色档按矩阵内最大累计秒数归一：无活动 lv0，其余按相对峰值的 25/50/75% 阈值落 lv1–lv4。
func (s *Server) buildWeekdayHeat(events []store.WatchEvent) []heatCell2D {
	var matrix [7][heatSlotCount]float64 // 行：周一…周日；列：凌晨/上午/下午/晚间
	var maxSeconds float64
	for _, ev := range events {
		if _, ok := s.library.Get(ev.VideoID); !ok {
			continue
		}
		local := ev.StartedAt.Local()
		row := (int(local.Weekday()) + 6) % 7 // Go 周日=0 → 换算为周一=0
		col := heatSlotOf(local.Hour())
		matrix[row][col] += ev.WatchSeconds
		if matrix[row][col] > maxSeconds {
			maxSeconds = matrix[row][col]
		}
	}

	cells := make([]heatCell2D, 0, 7*heatSlotCount)
	for row := 0; row < 7; row++ {
		for col := 0; col < heatSlotCount; col++ {
			sec := matrix[row][col]
			level := 0
			if maxSeconds > 0 && sec > 0 {
				pct := sec / maxSeconds * heatFullPct
				switch {
				case pct >= heatLevel4Pct:
					level = 4
				case pct >= heatLevel3Pct:
					level = 3
				case pct >= heatLevel2Pct:
					level = 2
				default:
					level = 1
				}
			}
			cells = append(cells, heatCell2D{
				Weekday: heatWeekdayNames[row],
				Slot:    heatSlotNames[col],
				Seconds: sec,
				Level:   level,
			})
		}
	}
	return cells
}

// buildRatingDistribution 基于全量评分统计 1–5 星各档数量，固定按 5★→1★ 降序返回 5 行；
// 百分比相对最高一档计数（取整，与既有 distItem 口径一致）。无评分时返回 nil 与 false，由模板渲染空态。
func buildRatingDistribution(ratings map[string]store.Rating) ([]distItem, bool) {
	if len(ratings) == 0 {
		return nil, false
	}
	var count [6]int // 下标 1–5 对应星级
	var maxCount int
	for _, r := range ratings {
		if r.Stars < 1 || r.Stars > 5 {
			continue
		}
		count[r.Stars]++
		if count[r.Stars] > maxCount {
			maxCount = count[r.Stars]
		}
	}
	rows := make([]distItem, 0, 5)
	for stars := 5; stars >= 1; stars-- {
		c := count[stars]
		pct := 0
		if maxCount > 0 {
			pct = int(math.Round(float64(c) * 100 / float64(maxCount)))
		}
		rows = append(rows, distItem{
			Name:    strings.Repeat("★", stars),
			Count:   c,
			Percent: pct,
		})
	}
	return rows, true
}

// REQ-011 观影足迹：人物 Top / 会话时长分布 / 往年今日。全部在请求时基于
// AllWatchEvents 与内存 Metadata 聚合，零 schema、零额外 IO。

// 各分区的固定上限（包内常量，不开放为配置项）。
const (
	personTopLimit = 5 // 导演、演员各自取前 5
	onThisDayLimit = 8 // 往年今日最多展示 8 条
)

// 会话时长分桶边界（秒，左闭右开，最后一桶右开）。
const (
	sessionBucket15Min  = 15 * 60
	sessionBucket30Min  = 30 * 60
	sessionBucket60Min  = 60 * 60
	sessionBucket120Min = 120 * 60
)

// personStat 是「常看导演/演员」的一项：名称、累计秒数、参与片数、条宽百分比与人物页链接。
type personStat struct {
	Name    string
	Seconds float64
	Videos  int
	Percent float64
	URL     string
	Kind    string // director | actor
}

// personAcc 是聚合阶段的累加器：同一人的累计秒数与去重视频集合。
type personAcc struct {
	seconds float64
	videos  map[string]bool
}

// sessionBucket 是单次观影时长分布的一行。
type sessionBucket struct {
	Key     string // lt15 | 15to30 | 30to60 | 60to120 | gte120
	Label   string
	Count   int
	Percent float64
}

// onThisDayItem 是「往年今日」的一条记录。
type onThisDayItem struct {
	Year    int
	Title   string
	VideoID string
}

// buildPersonTop 统计累计观看秒数最高的导演/演员各 Top N。
// 口径：仅统计仍在媒体库、且有元信息的视频；同一视频同一人多条会话重复累加；
// 排序为秒数降序 → 名称升序（确定性）。
func (s *Server) buildPersonTop(events []store.WatchEvent) (directors, actors []personStat) {
	dirAcc := map[string]*personAcc{}
	actAcc := map[string]*personAcc{}
	for _, ev := range events {
		if ev.WatchSeconds <= 0 {
			continue
		}
		if _, ok := s.library.Get(ev.VideoID); !ok {
			continue // 悬空事件与其它分区同口径跳过
		}
		md := s.library.Metadata(ev.VideoID)
		if md == nil {
			continue // 无元信息无法归属到人物
		}
		accumulatePersons(dirAcc, md.Directors, ev)
		accumulatePersons(actAcc, md.Actors, ev)
	}
	return topPersonStats(dirAcc, "director"), topPersonStats(actAcc, "actor")
}

// accumulatePersons 把一条事件的时长累加到若干人名下，并记录其参与片。
func accumulatePersons(acc map[string]*personAcc, names []string, ev store.WatchEvent) {
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		a := acc[name]
		if a == nil {
			a = &personAcc{videos: map[string]bool{}}
			acc[name] = a
		}
		a.seconds += ev.WatchSeconds
		a.videos[ev.VideoID] = true
	}
}

// topPersonStats 把累加器转成排序、截断并换算条宽百分比的展示切片。
func topPersonStats(acc map[string]*personAcc, kind string) []personStat {
	if len(acc) == 0 {
		return nil
	}
	items := make([]personStat, 0, len(acc))
	for name, a := range acc {
		items = append(items, personStat{
			Name:    name,
			Seconds: a.seconds,
			Videos:  len(a.videos),
			Kind:    kind,
			URL:     "/person/" + url.PathEscape(name), // 与模板 personURL 同口径
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Seconds != items[j].Seconds {
			return items[i].Seconds > items[j].Seconds
		}
		return items[i].Name < items[j].Name
	})
	if len(items) > personTopLimit {
		items = items[:personTopLimit]
	}
	maxSeconds := items[0].Seconds
	for i := range items {
		if maxSeconds > 0 {
			items[i].Percent = items[i].Seconds / maxSeconds * 100
		}
	}
	return items
}

// buildSessionDistribution 把每次播放会话的 watch_seconds 落入 5 个固定时长桶。
// 仅统计正时长且视频仍在库的事件；无任何会话时返回 nil 与 false。
func (s *Server) buildSessionDistribution(events []store.WatchEvent) ([]sessionBucket, bool) {
	buckets := []sessionBucket{
		{Key: "lt15", Label: "少于 15 分钟"},
		{Key: "15to30", Label: "15–30 分钟"},
		{Key: "30to60", Label: "30–60 分钟"},
		{Key: "60to120", Label: "1–2 小时"},
		{Key: "gte120", Label: "2 小时以上"},
	}
	total := 0
	for _, ev := range events {
		if ev.WatchSeconds <= 0 {
			continue
		}
		if _, ok := s.library.Get(ev.VideoID); !ok {
			continue
		}
		idx := 4
		switch {
		case ev.WatchSeconds < sessionBucket15Min:
			idx = 0
		case ev.WatchSeconds < sessionBucket30Min:
			idx = 1
		case ev.WatchSeconds < sessionBucket60Min:
			idx = 2
		case ev.WatchSeconds < sessionBucket120Min:
			idx = 3
		}
		buckets[idx].Count++
		total++
	}
	if total == 0 {
		return nil, false
	}
	maxCount := 0
	for _, b := range buckets {
		if b.Count > maxCount {
			maxCount = b.Count
		}
	}
	for i := range buckets {
		if maxCount > 0 {
			buckets[i].Percent = float64(buckets[i].Count) / float64(maxCount) * 100
		}
	}
	return buckets, true
}

// buildOnThisDay 匹配"往年同月同日"的观看记录：只取年份小于今年的本地日期，
// 按（年份 + 视频）去重，年份降序 → 开始时间降序，最多 onThisDayLimit 条。
// 闰日 2-29 只匹配历史闰年，不退化到 2-28。
func (s *Server) buildOnThisDay(events []store.WatchEvent, now time.Time) ([]onThisDayItem, bool) {
	type seenKey struct {
		year    int
		videoID string
	}
	type picked struct {
		item  onThisDayItem
		start time.Time
	}
	seen := map[seenKey]bool{}
	var picks []picked
	for _, ev := range events {
		local := ev.StartedAt.Local()
		if local.Year() >= now.Year() {
			continue // 今年（含未来异常时间）不计入"往年"
		}
		if local.Month() != now.Month() || local.Day() != now.Day() {
			continue
		}
		v, ok := s.library.Get(ev.VideoID)
		if !ok {
			continue
		}
		key := seenKey{year: local.Year(), videoID: ev.VideoID}
		if seen[key] {
			continue // 同一视频同年同日多次会话只展示一次
		}
		seen[key] = true
		title := v.Name
		if md := s.library.Metadata(ev.VideoID); md != nil && strings.TrimSpace(md.Title) != "" {
			title = md.Title
		}
		picks = append(picks, picked{
			item:  onThisDayItem{Year: local.Year(), Title: title, VideoID: ev.VideoID},
			start: local,
		})
	}
	if len(picks) == 0 {
		return nil, false
	}
	sort.Slice(picks, func(i, j int) bool {
		if picks[i].item.Year != picks[j].item.Year {
			return picks[i].item.Year > picks[j].item.Year
		}
		return picks[i].start.After(picks[j].start)
	})
	if len(picks) > onThisDayLimit {
		picks = picks[:onThisDayLimit]
	}
	out := make([]onThisDayItem, 0, len(picks))
	for _, p := range picks {
		out = append(out, p.item)
	}
	return out, true
}

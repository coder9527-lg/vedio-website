package server

import (
	"net/http"
	"strconv"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/jobstatus"
)

// 页面时间统一展示格式；零值时间在视图层转成文案，避免模板渲染出 0001-01-01 脏数据。
const jobTimeLayout = "2006-01-02 15:04:05"

// jobView 是后台任务在页面上的一行展示数据，已把时间零值、周期、状态转换为人类可读文案。
type jobView struct {
	Name       string
	StatusText string // 运行中 / 已停用
	Interval   string // 周期文案，如“1 小时”“事件驱动（防抖 2 秒）”
	LastRun    string // 上次运行：尚未运行 / 具体时间
	NextRun    string // 下次运行：— / 具体时间
	Result     string // 最近结果摘要或错误信息
	HasError   bool   // 最近一次是否为失败，用于模板加错误样式
	RunCount   int64
}

// jobsPageData 内嵌 basePage 以复用站点布局与按角色显隐能力。
type jobsPageData struct {
	basePage
	Jobs []jobView
}

// handleJobsPage 渲染后台任务只读页面（system.health，admin 专属）。
func (s *Server) handleJobsPage(w http.ResponseWriter, r *http.Request) {
	data := &jobsPageData{
		basePage: basePage{Title: "后台任务", AuthEnabled: s.authEnabled()},
		Jobs:     s.buildJobViews(),
	}
	s.renderWithUser(w, r, "jobs.html", data)
}

// handleJobsAPI 返回后台任务原始状态快照，供脚本化巡检；页面渲染走 buildJobViews 视图转换。
func (s *Server) handleJobsAPI(w http.ResponseWriter, r *http.Request) {
	snap := s.jobSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"count": len(snap),
		"jobs":  snap,
	})
}

// jobSnapshot 安全取快照：注册表为 nil（测试/装配遗漏）时返回空切片而非 panic。
func (s *Server) jobSnapshot() []jobstatus.Status {
	if s.jobs == nil {
		return []jobstatus.Status{}
	}
	return s.jobs.Snapshot()
}

// buildJobViews 把注册表快照转换为页面视图；nil 注册表返回空切片触发空态。
func (s *Server) buildJobViews() []jobView {
	snap := s.jobSnapshot()
	views := make([]jobView, 0, len(snap))
	for _, st := range snap {
		v := jobView{
			Name:       st.Name,
			StatusText: "运行中",
			Interval:   durationCN(st.Interval),
			LastRun:    "尚未运行",
			NextRun:    "—",
			RunCount:   st.RunCount,
		}
		if !st.Enabled {
			v.StatusText = "已停用"
		}
		if st.EventDriven {
			v.Interval = "事件驱动（防抖 " + durationCN(st.Interval) + "）"
		}
		if !st.LastRun.IsZero() {
			v.LastRun = st.LastRun.Format(jobTimeLayout)
		}
		// 仅启用、固定周期且已推算出下次时间时展示；事件驱动/停用/未运行统一“—”
		if st.Enabled && !st.EventDriven && !st.NextRun.IsZero() {
			v.NextRun = st.NextRun.Format(jobTimeLayout)
		}
		if st.LastError != "" {
			v.HasError = true
			v.Result = st.LastError
		} else {
			v.Result = st.LastResult
		}
		views = append(views, v)
	}
	return views
}

// durationCN 把周期转中文人类可读：小时/分钟/秒，不足一秒按毫秒兜底。
func durationCN(d time.Duration) string {
	switch {
	case d <= 0:
		return "—"
	case d >= time.Hour:
		h := int(d / time.Hour)
		rem := d % time.Hour
		if rem == 0 {
			return pluralCN(h, "小时")
		}
		return pluralCN(h, "小时") + pluralCN(int(rem/time.Minute), "分钟")
	case d >= time.Minute:
		m := int(d / time.Minute)
		rem := d % time.Minute
		if rem == 0 {
			return pluralCN(m, "分钟")
		}
		return pluralCN(m, "分钟") + pluralCN(int(rem/time.Second), "秒")
	default:
		sec := int(d / time.Second)
		if sec == 0 {
			return pluralCN(int(d/time.Millisecond), "毫秒")
		}
		return pluralCN(sec, "秒")
	}
}

// pluralCN 拼接数值与中文单位（中文单位无单复数差异，统一直接拼接）。
func pluralCN(n int, unit string) string {
	return strconv.Itoa(n) + " " + unit
}

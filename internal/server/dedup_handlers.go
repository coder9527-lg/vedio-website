package server

import (
	"errors"
	"net/http"

	"github.com/coder9527-lg/vedio-website/internal/media"
)

// handleDedupStart 启动片库内容级重复与低质量检测（后台内存单任务）。
// 任务异步执行，立即返回 202 与状态快照；已有任务运行中 → 409。
// 纯文件读取与内存聚合，不依赖 SQLite，无 503 降级分支。
func (s *Server) handleDedupStart(w http.ResponseWriter, r *http.Request) {
	st, err := s.dedup.StartDedup()
	if err != nil {
		if errors.Is(err, media.ErrDedupRunning) {
			// 运行中再次启动：回传当前进度，前端可直接切到进度视图
			writeJSON(w, http.StatusConflict, st)
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, st)
}

// handleDedupStatus 返回当前/最近一次检测任务快照。
// 从未启动过时返回 running=false 的空报告（非 nil 切片），不报错、不产生 IO。
func (s *Server) handleDedupStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.dedup.Status())
}

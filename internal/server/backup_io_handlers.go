package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/coder9527-lg/vedio-website/internal/store"
)

// REQ-004 个人数据全量备份与恢复的 HTTP 编排。
// 导出为单个 JSON 文件下载；导入为 multipart 上传，覆盖式恢复 9 类数据、
// 播放列表只新建不覆盖。契约（10 MiB、严格 JSON、版本校验、统一错误体）与播放列表导入导出对齐。

// 全量备份文件的体积上限与格式版本（独立于播放列表文件，互不影响）。
const (
	maxBackupImport  = 10 << 20 // 单个备份文件 10 MiB
	backupFileVersion = 1       // 全量备份文件格式版本
)

// backupExportFile 是全量备份 JSON 的顶层结构，包一层版本与导出时间。
type backupExportFile struct {
	Version    int                `json:"version"`
	ExportedAt time.Time          `json:"exportedAt"`
	Data       *store.BackupData  `json:"data"`
}

// backupImportResult 汇总一次导入的处理结果，计数透传 store 层并补充播放列表段。
type backupImportResult struct {
	Restored  *store.BackupRestoreCounts  `json:"restored"`
	Playlists *store.PlaylistRestoreCounts `json:"playlists"`
}

// handleExportBackup 导出全部个人化数据为单个备份 JSON 文件。
// 仅在启用持久化时可用；空库也返回 200（各分区为空数组），导出空表是合法结果。
func (s *Server) handleExportBackup(w http.ResponseWriter, r *http.Request) {
	if !s.requireStore(w) {
		return
	}
	data, err := s.store.BackupAll()
	if err != nil {
		log.Printf("组装全量备份失败: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "导出失败"})
		return
	}
	out := backupExportFile{
		Version:    backupFileVersion,
		ExportedAt: time.Now().UTC(),
		Data:       data,
	}
	body, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		log.Printf("序列化全量备份失败: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "导出失败"})
		return
	}
	// 文件名只含 ASCII，时间用 UTC，规避 RFC 5987 编码分支
	fileName := "backup-" + time.Now().UTC().Format("20060102-150405") + ".json"
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+fileName+`"`)
	if _, err := w.Write(body); err != nil {
		log.Printf("写入全量备份响应失败: %v", err)
	}
}

// handleImportBackup 接收 multipart 上传的备份 JSON，覆盖式恢复本机个人化数据。
// 权限在路由层挂 content.organize（admin/pm）；viewer 由中间件拦为 403。
func (s *Server) handleImportBackup(w http.ResponseWriter, r *http.Request) {
	if !s.requireStore(w) {
		return
	}
	// maxMemory 仅决定内存/临时文件分界，体积上限在读取后二次校验
	if err := r.ParseMultipartForm(maxBackupImport); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无法解析上传表单"})
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少导入文件"})
		return
	}
	defer file.Close()

	// 多读 1 字节用于判断是否超限，避免信任客户端声明的大小
	data, err := io.ReadAll(io.LimitReader(file, maxBackupImport+1))
	if err != nil {
		log.Printf("读取备份导入文件失败: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取导入文件失败"})
		return
	}
	if len(data) > maxBackupImport {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "导入文件不能超过 10 MiB"})
		return
	}
	if len(data) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "导入文件为空"})
		return
	}

	var doc backupExportFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // 拒绝未知字段，及早发现格式不匹配
	if err := dec.Decode(&doc); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "导入文件不是有效的备份 JSON"})
		return
	}
	if dec.More() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "导入文件不是有效的备份 JSON"})
		return
	}
	if doc.Version != backupFileVersion {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "不支持的备份文件版本"})
		return
	}
	if doc.Data == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "备份文件缺少数据分区"})
		return
	}

	// 悬空判定：以本机媒体库为准，缺失的视频/剧对应条目跳过，不写脏数据。
	opts := store.BackupRestoreOptions{
		VideoExists: func(videoID string) bool {
			_, ok := s.library.Get(videoID)
			return ok
		},
		ShowExists: func(showID string) bool {
			_, ok := s.library.GetShow(showID)
			return ok
		},
	}

	// 覆盖式恢复 9 类数据，单事务；失败整体回滚，不会产生半成品
	restored, err := s.store.RestoreBackup(doc.Data, opts)
	if err != nil {
		log.Printf("覆盖式恢复备份失败: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "导入失败"})
		return
	}

	// 播放列表沿用「只新建不覆盖」，在覆盖事务提交后独立执行
	plCounts, err := s.store.RestorePlaylistsAppend(doc.Data.Playlists, opts.VideoExists)
	if err != nil {
		log.Printf("恢复播放列表失败: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "导入失败"})
		return
	}

	writeJSON(w, http.StatusOK, backupImportResult{
		Restored:  restored,
		Playlists: plCounts,
	})
}

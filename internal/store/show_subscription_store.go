package store

import (
	"fmt"
	"strings"
	"time"
)

// ShowSubscription 是一条「追剧订阅」记录。
// BaselineModTime 为订阅时该剧最新集的 ModTime 快照，晚于它的成员视频即视为订阅后的新集。
type ShowSubscription struct {
	ShowID          string    `json:"showId"`
	BaselineModTime time.Time `json:"baselineModTime"`
	CreatedAt       time.Time `json:"createdAt"`
}

// AddShowSubscription 订阅剧集；已存在时保留首次订阅的基线与时间（DO NOTHING），不重复建行。
func (s *Store) AddShowSubscription(showID string, baseline time.Time) error {
	if showID == "" {
		return fmt.Errorf("showID 不能为空")
	}
	now := time.Now().UTC()
	_, err := s.db.Exec(
		`INSERT INTO show_subscriptions(show_id, baseline_modtime, created_at) VALUES(?, ?, ?)
		 ON CONFLICT(show_id) DO NOTHING`,
		showID, baseline.UTC(), now,
	)
	return err
}

// RemoveShowSubscription 取消订阅；删除不存在的 ID 不报错（幂等）。
func (s *Store) RemoveShowSubscription(showID string) error {
	if showID == "" {
		return fmt.Errorf("showID 不能为空")
	}
	_, err := s.db.Exec(`DELETE FROM show_subscriptions WHERE show_id = ?`, showID)
	return err
}

// IsShowSubscribed 查询某部剧是否已订阅。
func (s *Store) IsShowSubscribed(showID string) (bool, error) {
	var n int
	err := s.db.QueryRow(
		`SELECT COUNT(1) FROM show_subscriptions WHERE show_id = ?`, showID,
	).Scan(&n)
	return n > 0, err
}

// ListShowSubscriptions 返回全部订阅记录（按订阅时间倒序）。
func (s *Store) ListShowSubscriptions() ([]ShowSubscription, error) {
	rows, err := s.db.Query(
		`SELECT show_id, baseline_modtime, created_at FROM show_subscriptions ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ShowSubscription
	for rows.Next() {
		var it ShowSubscription
		if err := rows.Scan(&it.ShowID, &it.BaselineModTime, &it.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// RemoveShowSubscriptionsByIDs 批量清理悬空订阅（剧集已被删除时惰性归档），ID 列表为空时不执行。
func (s *Store) RemoveShowSubscriptionsByIDs(showIDs []string) error {
	if len(showIDs) == 0 {
		return nil
	}
	placeholders := make([]string, 0, len(showIDs))
	args := make([]any, 0, len(showIDs))
	for _, id := range showIDs {
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}
	_, err := s.db.Exec(
		`DELETE FROM show_subscriptions WHERE show_id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	return err
}

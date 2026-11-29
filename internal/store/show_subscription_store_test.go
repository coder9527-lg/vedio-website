package store

import (
	"testing"
	"time"
)

// TestShowSubscriptionLifecycle 验证追剧订阅：空库、订阅幂等且保留首次基线、查询、列表倒序、取消幂等、空 ID 报错。
func TestShowSubscriptionLifecycle(t *testing.T) {
	st := openTestStore(t)

	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	// 空库：未订阅、列表为空
	if ok, err := st.IsShowSubscribed("show-1"); err != nil || ok {
		t.Fatalf("空库 IsShowSubscribed 应 false, ok=%v err=%v", ok, err)
	}
	if items, err := st.ListShowSubscriptions(); err != nil || len(items) != 0 {
		t.Fatalf("空库列表应为空, items=%v err=%v", items, err)
	}

	// 订阅两部剧
	if err := st.AddShowSubscription("show-1", base); err != nil {
		t.Fatalf("订阅 show-1 失败: %v", err)
	}
	if err := st.AddShowSubscription("show-2", base.Add(time.Hour)); err != nil {
		t.Fatalf("订阅 show-2 失败: %v", err)
	}
	// 重复订阅幂等：不报错、不重复建行，且基线保持首次值
	if err := st.AddShowSubscription("show-1", base.Add(48*time.Hour)); err != nil {
		t.Fatalf("重复订阅应幂等: %v", err)
	}
	if n := subscriptionCount(t, st); n != 2 {
		t.Fatalf("重复订阅后应仍为 2 行，实际 %d", n)
	}
	items, err := st.ListShowSubscriptions()
	if err != nil {
		t.Fatalf("ListShowSubscriptions 失败: %v", err)
	}
	var got *ShowSubscription
	for i := range items {
		if items[i].ShowID == "show-1" {
			got = &items[i]
		}
	}
	if got == nil || !got.BaselineModTime.Equal(base) {
		t.Fatalf("重复订阅不得覆盖首次基线，got=%+v", got)
	}

	if ok, _ := st.IsShowSubscribed("show-1"); !ok {
		t.Error("show-1 应已订阅")
	}

	// 列表按订阅时间倒序：show-2 晚订阅，应排首位
	if len(items) != 2 || items[0].ShowID != "show-2" || items[1].ShowID != "show-1" {
		t.Fatalf("列表顺序应为 show-2,show-1，实际 %+v", items)
	}

	// 取消：存在则删除，再查为 false；取消不存在的 ID 幂等
	if err := st.RemoveShowSubscription("show-1"); err != nil {
		t.Fatalf("取消订阅失败: %v", err)
	}
	if ok, _ := st.IsShowSubscribed("show-1"); ok {
		t.Error("show-1 取消后不应在订阅清单中")
	}
	if err := st.RemoveShowSubscription("not-exist"); err != nil {
		t.Fatalf("取消不存在的记录应幂等，实际: %v", err)
	}

	// 空 showID 报错
	if err := st.AddShowSubscription("", base); err == nil {
		t.Error("空 showID 订阅应报错")
	}
	if err := st.RemoveShowSubscription(""); err == nil {
		t.Error("空 showID 取消应报错")
	}
}

// TestShowSubscriptionBatchRemove 验证悬空订阅的批量清理与空切片短路。
func TestShowSubscriptionBatchRemove(t *testing.T) {
	st := openTestStore(t)
	base := time.Now().UTC()

	for _, id := range []string{"a", "b", "c"} {
		if err := st.AddShowSubscription(id, base); err != nil {
			t.Fatalf("订阅 %s 失败: %v", id, err)
		}
	}
	// 空切片不应报错也不应清表
	if err := st.RemoveShowSubscriptionsByIDs(nil); err != nil {
		t.Fatalf("空切片批量清理应短路: %v", err)
	}
	if n := subscriptionCount(t, st); n != 3 {
		t.Fatalf("空切片后应仍为 3 行，实际 %d", n)
	}

	if err := st.RemoveShowSubscriptionsByIDs([]string{"a", "c"}); err != nil {
		t.Fatalf("批量清理失败: %v", err)
	}
	if n := subscriptionCount(t, st); n != 1 {
		t.Fatalf("批量清理后应剩 1 行，实际 %d", n)
	}
	if ok, _ := st.IsShowSubscribed("b"); !ok {
		t.Error("未在清理列表中的 b 应保留")
	}
}

// subscriptionCount 返回订阅表行数，仅供本测试断言使用。
func subscriptionCount(t *testing.T, st *Store) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(1) FROM show_subscriptions`).Scan(&n); err != nil {
		t.Fatalf("统计订阅行数失败: %v", err)
	}
	return n
}

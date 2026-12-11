package subscription

import (
	"testing"

	"gvboard/internal/model"
)

func TestDisplayNames(t *testing.T) {
	p1, p2 := int64(1), int64(2)
	plans := map[int64]*model.Plan{1: {ID: 1, Name: "标准"}, 2: {ID: 2, Name: "高级"}}
	subs := []model.Subscription{
		{ID: 30, PlanID: &p1},
		{ID: 10, PlanID: &p1},
		{ID: 20, PlanID: &p1, Name: "家里用"},
		{ID: 40, PlanID: &p2},
		{ID: 50},
		{ID: 60, PlanID: &p1},
		{ID: 70},
	}
	got := DisplayNames(subs, plans, "订阅")
	want := map[int64]string{10: "标准", 20: "家里用", 30: "标准 (2)", 40: "高级", 50: "订阅", 60: "标准 (3)", 70: "订阅 (2)"}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("订阅 %d 显示名称 = %q，期望 %q", id, got[id], w)
		}
	}
	if subs[0].ID != 30 {
		t.Fatal("不应改变传入切片的顺序")
	}
}

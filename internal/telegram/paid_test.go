package telegram

import (
	"context"
	"strings"
	"testing"
	"time"

	"gvboard/internal/cache"
	"gvboard/internal/model"
	"gvboard/internal/order"
)

// paidOrder 写入一笔开通中的已收款订单并触发收款回调。
func (e *env) paidOrder(t *testing.T, o *model.Order) *model.Order {
	t.Helper()
	if o.Period == "" {
		o.Type, o.Period = model.OrderTypeDeposit, order.PeriodDeposit
	}
	now := time.Now().Unix()
	o.Status, o.PaidAt = model.OrderStatusProcessing, &now
	if err := e.DB.Create(o).Error; err != nil {
		t.Fatal(err)
	}
	e.OnPaid(context.Background(), o)
	return o
}

// open 模拟订单开通成功。
func (e *env) open(t *testing.T, o *model.Order, subID *int64) {
	t.Helper()
	if err := e.DB.Model(o).Updates(map[string]any{"status": model.OrderStatusCompleted, "subscription_id": subID}).Error; err != nil {
		t.Fatal(err)
	}
	o.Status, o.SubscriptionID = model.OrderStatusCompleted, subID
	e.OnOrderOpened(context.Background(), o)
}

// paid 收款并开通一笔订单。
func (e *env) paid(t *testing.T, o *model.Order) {
	t.Helper()
	e.open(t, e.paidOrder(t, o), nil)
}

func TestPaidAdminNotify(t *testing.T) {
	eachDriver(t, func(t *testing.T, e *env) {
		ctx := context.Background()
		admin, _ := e.user(t)
		e.DB.Model(admin).Update("is_admin", 1)
		e.bindDirect(t, admin, 2001)
		inviter, _ := e.user(t)
		buyer, sub := e.user(t)
		e.DB.Model(buyer).Update("invite_user_id", inviter.ID)
		e.bindDirect(t, buyer, 5005)
		plan := e.plan(t, 1999)
		pay := &model.Payment{UUID: "paid-notify", Payment: "EPay", Name: "支付<宝>", Config: model.JSON(`{}`)}
		if err := e.DB.Create(pay).Error; err != nil {
			t.Fatal(err)
		}
		coupon := &model.Coupon{Code: "SAVE<10>", Name: "立减", Type: 1, Value: 10, StartedAt: 1, EndedAt: 2}
		if err := e.DB.Create(coupon).Error; err != nil {
			t.Fatal(err)
		}
		expired := time.Date(2030, 1, 2, 3, 4, 5, 0, time.Local).Unix()
		e.DB.Model(sub).Update("expired_at", expired)

		// 今天已有一笔收款；待支付订单不计入今日收入
		e.paid(t, &model.Order{UserID: inviter.ID, TradeNo: "P0", TotalAmount: 1000})
		e.DB.Create(&model.Order{UserID: inviter.ID, TradeNo: "P00", TotalAmount: 777, Period: order.PeriodDeposit, Type: model.OrderTypeDeposit})
		e.api.reset()

		cb := "CB<1>"
		o := e.paidOrder(t, &model.Order{
			UserID: buyer.ID, PlanID: plan.ID, PaymentID: &pay.ID, CouponID: &coupon.ID, Type: model.OrderTypeNew, Period: order.PeriodMonth,
			TradeNo: "P1", CallbackNo: &cb, TotalAmount: 1999, Source: order.SourceClient + "Clash<Verge>",
		})
		if n := len(e.api.messages(2001)); n != 0 {
			t.Fatalf("开通前不应通知管理员，实际 %d 条", n)
		}

		e.open(t, o, &sub.ID)
		wantContains(t, e.api.last(2001),
			"💰 成功收款 19.99 元", "订 单 号: <code>P1</code>", "回调单号: <code>CB&lt;1&gt;</code>", "订单类型: 新购",
			"购买套餐: 标准&lt;套餐&gt;", "套餐周期: 月付", "支付接口: 支付&lt;宝&gt;", "支付渠道: EPay",
			"优 惠 券: <code>SAVE&lt;10&gt;</code>", "下单来源: 客户端（Clash&lt;Verge&gt;）",
			"用户邮箱: <code>"+buyer.Email+"</code>", "邀 请 人: <code>"+inviter.Email+"</code>",
			"注册日期: "+time.Unix(buyer.CreatedAt, 0).Format(time.DateTime),
			`绑定 TG: <a href="tg://user?id=5005">5005</a>`,
			"到期时间: "+time.Unix(expired, 0).Format(time.DateTime), "今日总收入: 29.99 元")
		if strings.Contains(e.api.last(2001), "⚠️") {
			t.Fatal("已开通的订单不应附带未开通提醒")
		}

		// 同一订单只通知一次
		e.OnOrderOpened(ctx, o)
		if err := e.flushPaidNotify(ctx, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if n := len(e.api.messages(2001)); n != 1 {
			t.Fatalf("同一订单应只通知一次，实际 %d 条", n)
		}
	})
}

func TestPaidAdminNotifyFallback(t *testing.T) {
	eachDriver(t, func(t *testing.T, e *env) {
		ctx := context.Background()
		admin, _ := e.user(t)
		e.DB.Model(admin).Update("is_admin", 1)
		e.bindDirect(t, admin, 2001)
		buyer, _ := e.user(t)

		// 收款超过 5 分钟仍未开通：附带提醒
		e.paidOrder(t, &model.Order{UserID: buyer.ID, TradeNo: "F1", TotalAmount: 100, Source: order.SourceWeb + "a.example.com"})
		if err := e.flushPaidNotify(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		if n := len(e.api.messages(2001)); n != 0 {
			t.Fatalf("未超时不应补发，实际 %d 条", n)
		}
		if err := e.flushPaidNotify(ctx, time.Now().Add(paidNotifyDelay+time.Second)); err != nil {
			t.Fatal(err)
		}
		wantContains(t, e.api.last(2001), "⚠️ 该订单收款已超过 5 分钟仍未开通", "订单类型: 充值", "购买套餐: 充值",
			"下单来源: a.example.com", "邀 请 人: 无", "优 惠 券: 无", "支付渠道: -", "绑定 TG: 未绑定", "到期时间: -", "回调单号: -")

		// 开通先于记录待发送通知完成：定时任务立即补发，不带提醒
		e.api.reset()
		o := e.paidOrder(t, &model.Order{UserID: buyer.ID, TradeNo: "F2", TotalAmount: 100, Source: order.SourceTelegram})
		e.DB.Model(o).Update("status", model.OrderStatusCompleted)
		if err := e.flushPaidNotify(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		got := e.api.last(2001)
		wantContains(t, got, "订 单 号: <code>F2</code>", "下单来源: Telegram 机器人")
		if strings.Contains(got, "⚠️") {
			t.Fatal("已开通的订单不应附带未开通提醒")
		}

		// 机器人关闭时不记录待发送通知
		e.set(t, map[string]any{"telegram_bot_enable": 0})
		e.paidOrder(t, &model.Order{UserID: buyer.ID, TradeNo: "F3", TotalAmount: 100})
		if n, _ := e.Cache.ZCard(ctx, e.Cache.KeyOf(cache.KeyPaidNotifyPending, nil)).Result(); n != 0 {
			t.Fatalf("机器人关闭时不应记录待发送通知，实际 %d 条", n)
		}
	})
}

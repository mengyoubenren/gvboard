package telegram

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"gvboard/internal/cache"
	"gvboard/internal/i18n"
	"gvboard/internal/model"
	"gvboard/internal/order"
	"gvboard/internal/scheduler"
)

// paidNotifyDelay 收款后超过该时间仍未开通时，管理员收款通知附带未开通提醒（决策 D97）。
const paidNotifyDelay = 5 * time.Minute

// OnPaid 支付回调确认收款：立即通知下单用户（D51）；管理员通知等订单开通后发送，带上开通后的到期时间（决策 D97）。
func (s *Service) OnPaid(ctx context.Context, o *model.Order) {
	if s.Enabled() {
		err := s.Cache.ZAdd(ctx, s.Cache.KeyOf(cache.KeyPaidNotifyPending, nil),
			redis.Z{Score: float64(time.Now().Unix()), Member: o.TradeNo}).Err()
		if err != nil {
			s.log().Warn("记录待发送的收款通知失败，改为立即发送", zap.Error(err))
			s.notifyPaidAdmin(ctx, o.TradeNo, false)
		}
	}
	params := i18n.Params{"amount": money(o.TotalAmount), "trade_no": "<code>" + esc(o.TradeNo) + "</code>"}
	s.NotifyUser(ctx, o.UserID, NotifyOrder, func(locale string) string { return s.T(locale, "telegram.paid_user", params) })
}

// OnOrderOpened 订单开通成功：该订单有待发送的收款通知时发给管理员。
func (s *Service) OnOrderOpened(ctx context.Context, o *model.Order) {
	if s.takePaidNotify(ctx, o.TradeNo) {
		s.notifyPaidAdmin(ctx, o.TradeNo, true)
	}
}

// takePaidNotify 取出待发送的收款通知，返回是否由本次取出（开通与定时任务并发时只发一次）。
func (s *Service) takePaidNotify(ctx context.Context, tradeNo string) bool {
	n, err := s.Cache.ZRem(ctx, s.Cache.KeyOf(cache.KeyPaidNotifyPending, nil), tradeNo).Result()
	if err != nil {
		s.log().Warn("取出待发送的收款通知失败", zap.String("trade_no", tradeNo), zap.Error(err))
	}
	return n > 0
}

// PaidNotifyJob 每分钟补发收款通知：订单已开通（收款与开通几乎同时发生时可能漏发）或收款超过 paidNotifyDelay 仍未开通。
func (s *Service) PaidNotifyJob() scheduler.Job {
	return scheduler.Job{
		Name: "telegram_paid_notify", Spec: "* * * * *", NoOverlap: true,
		Run: func(ctx context.Context) error { return s.flushPaidNotify(ctx, time.Now()) },
	}
}

func (s *Service) flushPaidNotify(ctx context.Context, now time.Time) error {
	items, err := s.Cache.ZRangeWithScores(ctx, s.Cache.KeyOf(cache.KeyPaidNotifyPending, nil), 0, 199).Result()
	if err != nil {
		return err
	}
	for _, z := range items {
		no, _ := z.Member.(string)
		var status []int
		if err := s.DB.WithContext(ctx).Model(&model.Order{}).Where("trade_no = ?", no).Limit(1).Pluck("status", &status).Error; err != nil {
			return err
		}
		gone := len(status) == 0
		late := now.Sub(time.Unix(int64(z.Score), 0)) >= paidNotifyDelay
		if !gone && !late && status[0] != model.OrderStatusCompleted {
			continue
		}
		if s.takePaidNotify(ctx, no) && !gone {
			s.notifyPaidAdmin(ctx, no, true)
		}
	}
	return nil
}

// paidInfo 管理员收款通知中与语言无关的内容。email、telegram 已是 HTML，其余为原文。
type paidInfo struct {
	order                            model.Order
	email, inviter, registered, plan string
	payment, channel, coupon         string
	expired, telegram, callbackNo    string
	today                            int64
	unopened, longTerm               bool
}

// notifyPaidAdmin 发送管理员收款通知。checkOpened 为 true 时，订单仍未开通会附带提醒。
func (s *Service) notifyPaidAdmin(ctx context.Context, tradeNo string, checkOpened bool) {
	if !s.Enabled() {
		return
	}
	p, err := s.paidInfo(ctx, tradeNo)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			s.log().Error("查询收款通知内容失败", zap.String("trade_no", tradeNo), zap.Error(err))
		}
		return
	}
	p.unopened = checkOpened && p.order.Status != model.OrderStatusCompleted
	s.NotifyAdmins(ctx, TopicOrder, false, func(locale string) string { return s.paidText(locale, p) })
}

func (s *Service) paidInfo(ctx context.Context, tradeNo string) (*paidInfo, error) {
	db := s.DB.WithContext(ctx)
	p := &paidInfo{}
	if err := db.Where("trade_no = ?", tradeNo).Take(&p.order).Error; err != nil {
		return nil, err
	}
	o := &p.order
	var u model.User
	if err := db.Select("id", "email", "invite_user_id", "telegram_id", "created_at").Where("id = ?", o.UserID).Take(&u).Error; err != nil &&
		!errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	p.email = "<code>" + esc(u.Email) + "</code>"
	if u.CreatedAt > 0 {
		p.registered = time.Unix(u.CreatedAt, 0).Format(time.DateTime)
	}
	if u.TelegramID != nil {
		id := strconv.FormatInt(*u.TelegramID, 10)
		p.telegram = `<a href="tg://user?id=` + id + `">` + id + `</a>`
	}
	pluck := func(table, column string, id int64) (string, error) {
		var v []string
		if err := db.Table(table).Where("id = ?", id).Limit(1).Pluck(column, &v).Error; err != nil || len(v) == 0 {
			return "", err
		}
		return v[0], nil
	}
	var err error
	if u.InviteUserID != nil {
		if p.inviter, err = pluck("v2_user", "email", *u.InviteUserID); err != nil {
			return nil, err
		}
	}
	if o.Period != order.PeriodDeposit && o.PlanID > 0 {
		if p.plan, err = pluck("v2_plan", "name", o.PlanID); err != nil {
			return nil, err
		}
	}
	if o.PaymentID != nil {
		if p.payment, err = pluck("v2_payment", "name", *o.PaymentID); err != nil {
			return nil, err
		}
		if p.channel, err = pluck("v2_payment", "payment", *o.PaymentID); err != nil {
			return nil, err
		}
	}
	if o.CouponID != nil {
		if p.coupon, err = pluck("v2_coupon", "code", *o.CouponID); err != nil {
			return nil, err
		}
	}
	if o.CallbackNo != nil {
		p.callbackNo = *o.CallbackNo
	}
	if o.Period != order.PeriodDeposit && o.Status == model.OrderStatusCompleted && o.SubscriptionID != nil {
		var sub model.Subscription
		if err := db.Select("id", "expired_at").Where("id = ?", *o.SubscriptionID).Take(&sub).Error; err != nil &&
			!errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		if sub.ID != 0 {
			if sub.ExpiredAt == nil {
				p.longTerm = true
			} else {
				p.expired = time.Unix(*sub.ExpiredAt, 0).Format(time.DateTime)
			}
		}
	}
	y, m, d := time.Now().Date()
	from := time.Date(y, m, d, 0, 0, 0, 0, time.Local).Unix()
	err = db.Model(&model.Order{}).Where("paid_at >= ? AND status NOT IN (0, 2)", from).
		Select("COALESCE(SUM(total_amount), 0)").Scan(&p.today).Error
	if err != nil {
		return nil, err
	}
	return p, nil
}

// paidText 按语言生成管理员收款通知。
func (s *Service) paidText(locale string, p *paidInfo) string {
	t := func(key string) string { return s.T(locale, key, nil) }
	o := &p.order
	or := func(v, fallback string) string {
		if v == "" {
			return fallback
		}
		return v
	}
	plan := esc(p.plan)
	if o.Period == order.PeriodDeposit {
		plan = esc(t("Deposit"))
	}
	expired := "-"
	if p.longTerm {
		expired = esc(t("Long-term"))
	} else if p.expired != "" {
		expired = p.expired
	}
	text := s.T(locale, "telegram.paid_admin", i18n.Params{
		"amount":      money(o.TotalAmount),
		"trade_no":    "<code>" + esc(o.TradeNo) + "</code>",
		"callback_no": or(code(p.callbackNo), "-"),
		"type":        esc(t("telegram.order_type_" + strconv.Itoa(o.Type))),
		"plan":        or(plan, "-"),
		"period":      esc(periodName(t, o.Period)),
		"payment":     or(esc(p.payment), "-"),
		"channel":     or(esc(p.channel), "-"),
		"coupon":      or(code(p.coupon), esc(t("telegram.none"))),
		"source":      esc(s.sourceText(locale, o.Source)),
		"email":       p.email,
		"inviter":     or(code(p.inviter), esc(t("telegram.none"))),
		"registered":  or(p.registered, "-"),
		"telegram":    or(p.telegram, esc(t("telegram.not_bound"))),
		"expired":     expired,
		"today":       money(p.today),
	})
	if p.unopened {
		text = s.T(locale, "telegram.paid_admin_unopened", nil) + "\n\n" + text
	}
	return text
}

// sourceText 下单来源的显示文案。
func (s *Service) sourceText(locale, src string) string {
	switch {
	case strings.HasPrefix(src, order.SourceWeb):
		return strings.TrimPrefix(src, order.SourceWeb)
	case strings.HasPrefix(src, order.SourceClient):
		return s.T(locale, "telegram.source_client", i18n.Params{"name": strings.TrimPrefix(src, order.SourceClient)})
	case src == order.SourceTelegram:
		return s.T(locale, "telegram.source_bot", nil)
	case src == "":
		return s.T(locale, "telegram.unknown", nil)
	}
	return src
}

// code 非空时包成 <code>（已转义）。
func code(v string) string {
	if v == "" {
		return ""
	}
	return "<code>" + esc(v) + "</code>"
}

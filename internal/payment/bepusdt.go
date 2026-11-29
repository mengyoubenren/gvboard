package payment

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// BEpusdt 完整对接（见 BEpusdt/docs/api/api.md）：
//   - 填写交易类型时调用 /api/v1/order/create-transaction，直接进入指定链的付款页；
//   - 交易类型留空时调用 /api/v1/order/create-order，由用户在收银台自选币种 / 网络；
//   - 回调校验签名、状态（2 = 支付成功）与法币金额。
//
// 旧的 BEasyPaymentUSDT 保留不变，供已有支付方式继续使用。
func init() {
	Register("BEpusdt", bepusdtV2{})
}

type bepusdtV2 struct{}

func (bepusdtV2) SecretKeys() []string { return []string{"bepusdt_token"} }

func (bepusdtV2) Form() Form {
	return Form{
		input("bepusdt_url", "API 地址", "BEpusdt 地址，例如：https://pay.example.com"),
		input("bepusdt_token", "API Token", "BEpusdt 后台 → 系统管理 → 基本设置 → API 设置 → 对接令牌"),
		input("bepusdt_trade_type", "交易类型", "例如 usdt.trc20、usdc.polygon；留空则进入收银台由用户自选币种与网络"),
		input("bepusdt_currencies", "限定币种", "仅收银台模式生效，例如 USDT,USDC 或 -ETH,-BNB；留空不限制"),
		input("bepusdt_fiat", "法币", "CNY / USD / EUR / GBP / JPY，需与站点货币一致，默认 CNY"),
		input("bepusdt_timeout", "超时时间（秒）", "留空使用 BEpusdt 配置；交易模式最低 120，收银台模式最低 180"),
		input("bepusdt_rate", "汇率", "可选，例如 7.2、~1.02、+0.3；留空使用 BEpusdt 系统汇率"),
	}
}

// bepusdtSign 与 BEpusdt utils.EpusdtSign 一致：数据按 JSON 解码为 map[string]any 后，
// 跳过 signature、nil 与空字符串，键排序后以 %v 拼接 k=v，末尾追加 Token 做 MD5（小写）。
func bepusdtSign(p map[string]any, token string) string {
	keys := make([]string, 0, len(p))
	for k, v := range p {
		if k == "signature" || v == nil || v == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		v := p[k]
		if n, ok := v.(json.Number); ok {
			// 服务端解码为 float64，%v 格式化（如 1e+06）必须保持一致
			f, err := n.Float64()
			if err == nil {
				v = f
			}
		}
		parts[i] = k + "=" + fmt.Sprintf("%v", v)
	}
	return md5hex(strings.Join(parts, "&") + token)
}

func (bepusdtV2) Pay(e *Env, o *Order) (*Result, error) {
	base := strings.TrimRight(strings.TrimSpace(e.Config.Str("bepusdt_url")), "/")
	token := strings.TrimSpace(e.Config.Str("bepusdt_token"))
	if base == "" || token == "" {
		return nil, gatewayError("BEpusdt 配置不完整：请填写 API 地址与 API Token")
	}
	tradeType := strings.TrimSpace(e.Config.Str("bepusdt_trade_type"))
	fiat := strings.ToUpper(strings.TrimSpace(e.Config.Str("bepusdt_fiat")))
	if fiat == "" {
		fiat = "CNY"
	}
	p := map[string]any{
		"order_id":     o.TradeNo,
		"amount":       round2(o.TotalAmount),
		"fiat":         fiat,
		"notify_url":   o.NotifyURL,
		"redirect_url": o.ReturnURL,
		"name":         o.TradeNo,
	}
	if s := strings.TrimSpace(e.Config.Str("bepusdt_timeout")); s != "" {
		t, err := strconv.Atoi(s)
		if err != nil || t <= 0 {
			return nil, gatewayError("BEpusdt 超时时间必须为正整数")
		}
		p["timeout"] = float64(t)
	}
	path := "/api/v1/order/create-order"
	if tradeType != "" {
		path = "/api/v1/order/create-transaction"
		p["trade_type"] = tradeType
		if r := strings.TrimSpace(e.Config.Str("bepusdt_rate")); r != "" {
			p["rate"] = r
		}
	} else if c := strings.TrimSpace(e.Config.Str("bepusdt_currencies")); c != "" {
		p["currencies"] = c
	}
	p["signature"] = bepusdtSign(p, token)

	_, body, err := call(e, http.MethodPost, base+path, marshalJSON(p),
		map[string]string{"Content-Type": "application/json", "Accept": "application/json"})
	res := decodeObject(body)
	if err != nil || res == nil {
		return nil, gatewayError("BEpusdt 网络异常或响应无法解析")
	}
	if !statusOK(res) {
		return nil, gatewayError("BEpusdt 下单失败：" + messageOr(res, "未知错误"))
	}
	payURL := digStr(res, "data", "payment_url")
	if payURL == "" {
		return nil, gatewayError("BEpusdt 未返回付款链接")
	}
	return &Result{Type: 1, Data: payURL}, nil
}

func (bepusdtV2) Notify(e *Env, n *Notification) (*Paid, error) {
	token := strings.TrimSpace(e.Config.Str("bepusdt_token"))
	p := n.Params
	sign := strings.ToLower(p.Str("signature"))
	if token == "" || sign == "" || !hashEquals(bepusdtSign(p, token), sign) {
		return nil, errVerify
	}
	if s, ok := phpNum(p["status"]); !ok || int64(s) != 2 {
		return nil, errVerify
	}
	tradeNo, tradeID := p.Str("order_id"), p.Str("trade_id")
	if tradeNo == "" || tradeID == "" {
		return nil, errVerify
	}
	amt, ok := phpNum(p["amount"])
	if !ok {
		return nil, errVerify
	}
	cents := int64(math.Round(amt * 100))
	return &Paid{TradeNo: tradeNo, CallbackNo: tradeID, Reply: "ok", Amount: &cents}, nil
}

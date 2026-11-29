package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dop251/goja"
	"go.uber.org/zap"

	"gvboard/internal/httpx"
	"gvboard/internal/payment"
)

// JS 插件支付网关的限制（决策 D94）。
const (
	jsMaxPayments   = 5
	jsMaxPayFields  = 20
	jsMaxPayLabel   = 32
	jsMaxPayDesc    = 200
	jsMaxPayData    = 8192
	jsMaxPayReply   = 1000
	jsMaxPayFailMsg = 200
	jsMaxCallbackNo = 255
)

var (
	payNamePattern     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,15}$`)
	payFieldKeyPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,31}$`)
	errJSPayRejected   = errors.New("插件未确认支付")
)

type jsPayMeta struct {
	name    string
	form    payment.Form
	secrets []string
}

// jsPayField plugin.payment 的表单项。alert 的内容按纯文本显示（管理端以 HTML 渲染，必须转义）。
type jsPayField struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Content     string `json:"content"`
	Value       any    `json:"value"`
	Secret      bool   `json:"secret"`
}

// registerPayment plugin.payment(name, { form, pay, notify })。
func (vm *jsVM) registerPayment(call goja.FunctionCall) goja.Value {
	vm.mustSetup("支付方式")
	if err := vm.p.data.need(PermPayment); err != nil {
		vm.throw(err)
	}
	name := call.Argument(0).String()
	if !payNamePattern.MatchString(name) {
		vm.throwf("支付方式名称 %q 无效（字母开头，字母、数字、下划线，最多 16 个字符）", name)
	}
	if len(vm.payMeta) >= jsMaxPayments {
		vm.throwf("最多注册 %d 个支付方式", jsMaxPayments)
	}
	if slices.ContainsFunc(vm.payMeta, func(m jsPayMeta) bool { return m.name == name }) {
		vm.throwf("支付方式 %q 重复", name)
	}
	opts, ok := call.Argument(1).(*goja.Object)
	if !ok {
		vm.throwf("支付方式 %s 的参数必须是对象", name)
	}
	pay := vm.fn(opts.Get("pay"), "支付方式的 pay")
	notify := vm.fn(opts.Get("notify"), "支付方式的 notify")
	var fields []jsPayField
	if f := opts.Get("form"); f != nil && !goja.IsUndefined(f) && !goja.IsNull(f) {
		b, err := vm.toJSON(f)
		if err == nil {
			err = json.Unmarshal(b, &fields)
		}
		if err != nil {
			vm.throwf("支付方式 %s 的 form 必须是数组", name)
		}
	}
	meta, err := payMeta(name, fields)
	if err != nil {
		vm.throw(err)
	}
	vm.payFns = append(vm.payFns, pay)
	vm.notifyFns = append(vm.notifyFns, notify)
	vm.payMeta = append(vm.payMeta, meta)
	return goja.Undefined()
}

func payMeta(name string, fields []jsPayField) (jsPayMeta, error) {
	m := jsPayMeta{name: name, form: payment.Form{}, secrets: []string{}}
	if len(fields) > jsMaxPayFields {
		return m, fmt.Errorf("支付方式 %s 最多 %d 个表单项", name, jsMaxPayFields)
	}
	seen := map[string]bool{}
	for _, f := range fields {
		if !payFieldKeyPattern.MatchString(f.Key) || seen[f.Key] {
			return m, fmt.Errorf("支付方式 %s 的表单项标识 %q 无效或重复", name, f.Key)
		}
		seen[f.Key] = true
		switch f.Type {
		case "alert":
			if f.Content == "" || utf8.RuneCountInString(f.Content) > jsMaxPayDesc || f.Secret {
				return m, fmt.Errorf("支付方式 %s 的提示 %s 内容不能为空、不能超过 %d 个字符", name, f.Key, jsMaxPayDesc)
			}
			m.form = append(m.form, payment.Field{Key: f.Key, Type: "alert", Content: html.EscapeString(f.Content)})
		case "", "input":
			if f.Label == "" || utf8.RuneCountInString(f.Label) > jsMaxPayLabel || utf8.RuneCountInString(f.Description) > jsMaxPayDesc {
				return m, fmt.Errorf("支付方式 %s 的表单项 %s 名称不能为空且不能超过 %d 个字符，说明不能超过 %d 个字符", name, f.Key, jsMaxPayLabel, jsMaxPayDesc)
			}
			switch f.Value.(type) {
			case nil, string, float64, bool:
			default:
				return m, fmt.Errorf("支付方式 %s 的表单项 %s 默认值只能是字符串、数字或布尔值", name, f.Key)
			}
			m.form = append(m.form, payment.Field{Key: f.Key, Label: f.Label, Description: f.Description, Type: "input", Value: f.Value})
			if f.Secret {
				m.secrets = append(m.secrets, f.Key)
			}
		default:
			return m, fmt.Errorf("支付方式 %s 的表单项 %s 类型 %q 无效（input / alert）", name, f.Key, f.Type)
		}
	}
	return m, nil
}

// jsGateway 把 JS 插件注册的 pay / notify 转接为 payment.Gateway。
type jsGateway struct {
	p    *jsPlugin
	i    int
	meta jsPayMeta
}

var (
	_ payment.Gateway    = (*jsGateway)(nil)
	_ payment.SecretKeys = (*jsGateway)(nil)
)

func (g *jsGateway) Form() payment.Form   { return g.meta.form }
func (g *jsGateway) SecretKeys() []string { return g.meta.secrets }

func envCtx(e *payment.Env) context.Context {
	if e.Ctx != nil {
		return e.Ctx
	}
	return context.Background()
}

func (g *jsGateway) warn(msg string, err error) {
	g.p.m.log().Warn(msg, zap.String("plugin", g.p.pkg.manifest.Code), zap.String("payment", g.meta.name), zap.Error(err))
}

// Pay 调用 pay(config, order)，返回 { type: 0 二维码 / 1 跳转链接, data }；返回 plugin.fail(...) 时把提示显示给用户。
func (g *jsGateway) Pay(e *payment.Env, o *payment.Order) (*payment.Result, error) {
	order := map[string]any{
		"trade_no": o.TradeNo, "total_amount": o.TotalAmount, "user_id": o.UserID, "email": o.Email,
		"notify_url": o.NotifyURL, "return_url": o.ReturnURL, "user_agent": o.UserAgent, "client_ip": o.ClientIP,
	}
	var res *payment.Result
	var fail *jsFail
	err := g.p.call(envCtx(e), jsRouteTimeout, func(vm *jsVM) error {
		v, err := vm.settle(vm.payFns[g.i](goja.Undefined(), vm.toJS(e.Config), vm.toJS(order)))
		if err != nil {
			return err
		}
		if f, ok := v.Export().(*jsFail); ok {
			fail = f
			return nil
		}
		b, err := vm.toJSON(v)
		if err != nil {
			return err
		}
		res, err = decodePayResult(b)
		return err
	})
	if fail != nil {
		return nil, &httpx.Error{Status: http.StatusInternalServerError, Code: httpx.CodeInternal, Msg: truncate(fail.Message, jsMaxPayFailMsg)}
	}
	if err != nil {
		g.warn("插件支付方式下单失败", err)
		return nil, &httpx.Error{Status: http.StatusInternalServerError, Code: httpx.CodeInternal, Msg: "支付插件执行失败"}
	}
	return res, nil
}

func decodePayResult(b []byte) (*payment.Result, error) {
	var r struct {
		Type *int    `json:"type"`
		Data *string `json:"data"`
	}
	if b == nil || json.Unmarshal(b, &r) != nil || r.Type == nil || r.Data == nil {
		return nil, errors.New("pay 必须返回 { type, data }")
	}
	if *r.Type != 0 && *r.Type != 1 {
		return nil, errors.New("pay 返回的 type 只能是 0（二维码）或 1（跳转链接）")
	}
	if *r.Data == "" || len(*r.Data) > jsMaxPayData {
		return nil, fmt.Errorf("pay 返回的 data 不能为空、不能超过 %d 字节", jsMaxPayData)
	}
	return &payment.Result{Type: *r.Type, Data: *r.Data}, nil
}

// Notify 调用 notify(config, req)：验签失败或未支付时返回 null；成功时返回
// { trade_no, callback_no, amount, reply }，amount（实际支付金额，分）必填并由面板与订单应付金额核对。
func (g *jsGateway) Notify(e *payment.Env, n *payment.Notification) (*payment.Paid, error) {
	headers := map[string]string{}
	for k, v := range n.Header {
		if lk := strings.ToLower(k); lk != "cookie" && len(v) > 0 {
			headers[lk] = v[0]
		}
	}
	params := n.Params
	if params == nil {
		params = payment.Params{}
	}
	req := map[string]any{"params": params, "body": string(n.Body), "headers": headers}
	var paid *payment.Paid
	err := g.p.call(envCtx(e), jsRouteTimeout, func(vm *jsVM) error {
		obj := vm.toJS(req).ToObject(vm.rt)
		body := n.Body
		_ = obj.Set("json", func(goja.FunctionCall) goja.Value { return vm.parse(body) })
		v, err := vm.settle(vm.notifyFns[g.i](goja.Undefined(), vm.toJS(e.Config), obj))
		if err != nil {
			return err
		}
		if goja.IsUndefined(v) || goja.IsNull(v) || v.Export() == false {
			return errJSPayRejected
		}
		b, err := vm.toJSON(v)
		if err != nil {
			return err
		}
		paid, err = decodePaid(b)
		return err
	})
	if err != nil {
		if !errors.Is(err, errJSPayRejected) {
			g.warn("插件支付方式处理回调失败", err)
		}
		return nil, err
	}
	return paid, nil
}

func decodePaid(b []byte) (*payment.Paid, error) {
	var r struct {
		TradeNo    any    `json:"trade_no"`
		CallbackNo any    `json:"callback_no"`
		Amount     any    `json:"amount"`
		Reply      string `json:"reply"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&r); err != nil {
		return nil, errors.New("notify 必须返回 null 或 { trade_no, callback_no, amount, reply }")
	}
	tradeNo, callbackNo := scalarStr(r.TradeNo), scalarStr(r.CallbackNo)
	if tradeNo == "" || len(tradeNo) > 64 {
		return nil, errors.New("notify 返回的 trade_no 无效")
	}
	if len(callbackNo) > jsMaxCallbackNo {
		return nil, fmt.Errorf("notify 返回的 callback_no 不能超过 %d 个字符", jsMaxCallbackNo)
	}
	num, ok := r.Amount.(json.Number)
	amount, err := strconv.ParseInt(num.String(), 10, 64)
	if !ok || err != nil || amount < 0 {
		return nil, errors.New("notify 必须返回 amount（实际支付金额，单位分，非负整数）")
	}
	if len(r.Reply) > jsMaxPayReply {
		return nil, fmt.Errorf("notify 返回的 reply 不能超过 %d 字节", jsMaxPayReply)
	}
	return &payment.Paid{TradeNo: tradeNo, CallbackNo: callbackNo, Reply: r.Reply, Amount: &amount}, nil
}

// scalarStr 字符串或数字转为字符串，其它类型为空字符串。
func scalarStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	return ""
}

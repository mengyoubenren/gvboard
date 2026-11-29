package plugin

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"gvboard/internal/payment"
)

func TestJSPayMetaAndDecode(t *testing.T) {
	m, err := payMeta("P1", []jsPayField{
		{Key: "url", Label: "地址"},
		{Key: "key", Label: "密钥", Secret: true, Value: "x"},
		{Key: "tip", Type: "alert", Content: `<img src=x onerror=alert(1)>说明`},
	})
	if err != nil || len(m.form) != 3 || !slices.Equal(m.secrets, []string{"key"}) ||
		m.form[2].Content != "&lt;img src=x onerror=alert(1)&gt;说明" || m.form[0].Type != "input" {
		t.Fatalf("表单转换错误：%+v %v", m, err)
	}
	for _, bad := range [][]jsPayField{
		{{Key: "1x", Label: "a"}},
		{{Key: "a", Label: "a"}, {Key: "a", Label: "b"}},
		{{Key: "a"}},
		{{Key: "a", Label: "a", Type: "select"}},
		{{Key: "a", Type: "alert"}},
		{{Key: "a", Label: "a", Value: map[string]any{}}},
	} {
		if _, err := payMeta("P1", bad); err == nil {
			t.Errorf("无效表单应拒绝：%+v", bad)
		}
	}

	if r, err := decodePayResult([]byte(`{"type":1,"data":"https://pay.example.com/x"}`)); err != nil || r.Type != 1 || r.Data != "https://pay.example.com/x" {
		t.Fatalf("下单结果解析错误：%+v %v", r, err)
	}
	for _, bad := range []string{`{"type":2,"data":"x"}`, `{"type":1,"data":""}`, `{"data":"x"}`, `"x"`} {
		if _, err := decodePayResult([]byte(bad)); err == nil {
			t.Errorf("无效下单结果应拒绝：%s", bad)
		}
	}

	p, err := decodePaid([]byte(`{"trade_no":"T1","callback_no":12345,"amount":1050,"reply":"ok"}`))
	if err != nil || p.TradeNo != "T1" || p.CallbackNo != "12345" || p.Reply != "ok" || p.Amount == nil || *p.Amount != 1050 {
		t.Fatalf("回调结果解析错误：%+v %v", p, err)
	}
	for _, bad := range []string{
		`{"trade_no":"T1"}`,
		`{"trade_no":"T1","amount":10.5}`,
		`{"trade_no":"T1","amount":-1}`,
		`{"trade_no":"T1","amount":"100"}`,
		`{"trade_no":"","amount":1}`,
		`{"trade_no":{},"amount":1}`,
	} {
		if _, err := decodePaid([]byte(bad)); err == nil {
			t.Errorf("无效回调结果应拒绝（金额必填且为非负整数）：%s", bad)
		}
	}
}

// epaySignOf 按易支付文档手工计算签名，与示例插件对照。
func epaySignOf(raw, key string) string {
	s := md5.Sum([]byte(raw + key))
	return hex.EncodeToString(s[:])
}

func TestJSExampleEPayGateway(t *testing.T) {
	files := exampleFiles(t, "epay-gateway")
	eachDriver(t, func(t *testing.T, e *env) {
		ctx := context.Background()
		m := e.manager(t)
		newJSEnv(t, e, m)

		// 未声明 payment 权限时不能注册支付方式
		install(t, m, makeZip(t, map[string]string{
			"plugin.json": simpleManifest("jspaynoperm", "1"),
			"main.js":     `plugin.payment('NoPerm', { pay: function () {}, notify: function () {} });`,
		}))
		if v := statusOf(t, m, "jspaynoperm"); v.Status != StatusError || !strings.Contains(v.Error, "payment") {
			t.Fatalf("未声明权限应加载失败：%+v", v)
		}
		if _, ok := payment.Lookup("NoPerm"); ok {
			t.Fatal("未声明权限的支付方式不应注册")
		}
		// 不能与内置网关重名
		install(t, m, makeZip(t, map[string]string{
			"plugin.json": `{"code":"jspaydup","name":"重名","version":"1","permissions":["payment"]}`,
			"main.js":     `plugin.payment('EPay', { pay: function () {}, notify: function () {} });`,
		}))
		if v := statusOf(t, m, "jspaydup"); v.Status != StatusError {
			t.Fatalf("与内置网关重名应加载失败：%+v", v)
		}

		if v := install(t, m, makeZip(t, files)); v.Status != StatusOK || !slices.Equal(v.Features.Payments, []string{"JSEPay"}) {
			t.Fatalf("示例插件安装失败：%+v", v)
		}
		if _, ok := payment.Lookup("JSEPay"); ok || slices.Contains(payment.Names(), "JSEPay") {
			t.Fatal("插件未启用时支付方式不可用")
		}
		mustEnable(t, m, "epay_gateway")
		g, ok := payment.Lookup("JSEPay")
		if !ok || !slices.Contains(payment.Names(), "JSEPay") {
			t.Fatal("启用后应能找到支付方式")
		}
		if f := g.Form(); len(f) != 4 || f[2].Key != "key" {
			t.Fatalf("表单错误：%+v", f)
		}
		if sk, ok := g.(payment.SecretKeys); !ok || !slices.Equal(sk.SecretKeys(), []string{"key"}) {
			t.Fatal("密钥配置项应为 key")
		}

		cfg := payment.Config{"url": "https://pay.example.com/", "pid": 1001, "key": "k3y", "type": ""}
		env := &payment.Env{Ctx: ctx, Config: cfg}
		o := &payment.Order{TradeNo: "2026112900001", TotalAmount: 1050, NotifyURL: "https://a.example.com/n?x=1", ReturnURL: "https://a.example.com/r"}
		res, err := g.Pay(env, o)
		if err != nil || res.Type != 1 {
			t.Fatalf("下单失败：%+v %v", res, err)
		}
		u, err := url.Parse(res.Data.(string))
		if err != nil || u.Host != "pay.example.com" || u.Path != "/submit.php" {
			t.Fatalf("跳转地址错误：%v", res.Data)
		}
		q := u.Query()
		raw := "money=10.50&name=" + o.TradeNo + "&notify_url=" + o.NotifyURL + "&out_trade_no=" + o.TradeNo + "&pid=1001&return_url=" + o.ReturnURL
		if q.Get("sign") != epaySignOf(raw, "k3y") || q.Get("sign_type") != "MD5" || q.Has("type") || q.Get("notify_url") != o.NotifyURL {
			t.Fatalf("下单签名或参数错误：%v", q)
		}
		if _, err := g.Pay(&payment.Env{Ctx: ctx, Config: payment.Config{}}, o); err == nil || !strings.Contains(err.Error(), "未配置完整") {
			t.Fatalf("配置不完整时应返回插件的提示：%v", err)
		}

		params := payment.Params{"pid": "1001", "trade_no": "P99", "out_trade_no": o.TradeNo, "type": "alipay",
			"name": o.TradeNo, "money": "10.50", "trade_status": "TRADE_SUCCESS", "sign_type": "MD5"}
		params["sign"] = epaySignOf("money=10.50&name="+o.TradeNo+"&out_trade_no="+o.TradeNo+"&pid=1001&trade_no=P99&trade_status=TRADE_SUCCESS&type=alipay", "k3y")
		n := &payment.Notification{Params: params, Header: http.Header{}}
		paid, err := g.Notify(env, n)
		if err != nil || paid.TradeNo != o.TradeNo || paid.CallbackNo != "P99" || paid.Reply != "success" || paid.Amount == nil || *paid.Amount != 1050 {
			t.Fatalf("回调处理错误：%+v %v", paid, err)
		}
		params["money"] = "0.01"
		if _, err := g.Notify(env, n); err == nil {
			t.Fatal("签名不符的回调应拒绝")
		}

		// 升级插件后支付方式仍可用（旧版本注销后重新注册）
		files2 := map[string]string{"main.js": files["main.js"], "plugin.json": strings.Replace(files["plugin.json"], `"1.0.0"`, `"1.0.1"`, 1)}
		if v := install(t, m, makeZip(t, files2)); v.Status != StatusOK || v.Version != "1.0.1" {
			t.Fatalf("升级失败：%+v", v)
		}
		if g2, ok := payment.Lookup("JSEPay"); !ok || g2 == g {
			t.Fatal("升级后应注册新版本的支付方式")
		}

		if err := m.Disable(ctx, "epay_gateway"); err != nil {
			t.Fatal(err)
		}
		if _, ok := payment.Lookup("JSEPay"); ok {
			t.Fatal("停用后支付方式不可用")
		}
		if err := m.Delete(ctx, "epay_gateway"); err != nil {
			t.Fatal(err)
		}
		install(t, m, makeZip(t, map[string]string{
			"plugin.json": `{"code":"jspayother","name":"同名","version":"1","permissions":["payment"]}`,
			"main.js":     `plugin.payment('JSEPay', { pay: function () {}, notify: function () {} });`,
		}))
		if v := statusOf(t, m, "jspayother"); v.Status != StatusOK {
			t.Fatalf("删除插件后其支付方式名称应释放：%+v", v)
		}
	})
}

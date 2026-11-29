// 易支付签名：去掉 sign、sign_type 与空值，按参数名排序后以 k=v&k=v 拼接，末尾加商户密钥取 MD5。
function signOf(p, key) {
  var keys = Object.keys(p).filter(function (k) {
    return k !== 'sign' && k !== 'sign_type' && p[k] !== '' && p[k] !== null && p[k] !== undefined;
  }).sort();
  return crypto.md5(keys.map(function (k) { return k + '=' + p[k]; }).join('&') + key);
}

function query(p) {
  return Object.keys(p).map(function (k) {
    return encodeURIComponent(k) + '=' + encodeURIComponent(p[k]);
  }).join('&');
}

function str(v) {
  return v === undefined || v === null ? '' : String(v).trim();
}

plugin.payment('JSEPay', {
  // 支付方式的配置表单；secret 为 true 的项未填写时拒绝所有回调
  form: [
    { key: 'url', label: '接口地址', description: '易支付站点根地址，例如 https://pay.example.com' },
    { key: 'pid', label: '商户 ID' },
    { key: 'key', label: '商户密钥', secret: true },
    { key: 'type', label: '支付类型', description: '如 alipay、wxpay，留空由易支付收银台选择' }
  ],

  // 下单：order.total_amount 为应付金额（分，已含手续费）；返回 { type: 1, data: 跳转地址 } 或 { type: 0, data: 二维码内容 }
  pay: function (cfg, order) {
    if (!str(cfg.url) || !str(cfg.pid) || !str(cfg.key)) {
      return plugin.fail(500, '支付方式未配置完整');
    }
    var p = {
      pid: str(cfg.pid),
      type: str(cfg.type),
      out_trade_no: order.trade_no,
      notify_url: order.notify_url,
      return_url: order.return_url,
      name: order.trade_no,
      money: (order.total_amount / 100).toFixed(2)
    };
    if (!p.type) delete p.type;
    p.sign = signOf(p, str(cfg.key));
    p.sign_type = 'MD5';
    return { type: 1, data: str(cfg.url).replace(/\/+$/, '') + '/submit.php?' + query(p) };
  },

  // 回调：验签失败或未支付返回 null；成功返回订单号、平台流水号、实际支付金额（分，面板会与应付金额核对）
  notify: function (cfg, req) {
    var p = req.params;
    if (typeof p.sign !== 'string' || !crypto.equal(signOf(p, str(cfg.key)), p.sign.toLowerCase())) return null;
    if (p.trade_status !== 'TRADE_SUCCESS') return null;
    return {
      trade_no: p.out_trade_no,
      callback_no: p.trade_no,
      amount: Math.round(parseFloat(p.money) * 100),
      reply: 'success'
    };
  }
});

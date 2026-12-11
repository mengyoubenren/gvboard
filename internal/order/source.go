package order

import (
	"net/http"
	"net/url"
	"strings"

	"gvboard/internal/setting"
)

// 下单来源的存储格式（决策 D97）。
const (
	SourceWeb      = "web:"
	SourceClient   = "client:"
	SourceTelegram = "telegram"
)

// RequestSource 识别下单请求的来源：UA 命中设置 order_client_ua 时为客户端，否则为发起请求的前端域名
// （Origin，没有时取 Referer），都没有时为空。来源只用于展示，不参与任何校验。
func RequestSource(r *http.Request, clientUA string) string {
	rules, _ := setting.ParseClientUA(clientUA)
	if name := setting.MatchClientUA(rules, r.UserAgent()); name != "" {
		return SourceClient + name
	}
	for _, h := range []string{"Origin", "Referer"} {
		u, err := url.Parse(strings.TrimSpace(r.Header.Get(h)))
		if err == nil && u.Host != "" {
			return SourceWeb + strings.ToLower(u.Host)
		}
	}
	return ""
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

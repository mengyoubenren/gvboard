package order

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestSource(t *testing.T) {
	rules := "Clash Verge=clash-verge\n\nShadowrocket = Shadowrocket"
	cases := []struct {
		ua, origin, referer, want string
	}{
		{"clash-verge/v2.0.3", "https://a.example.com", "", "client:Clash Verge"},
		{"SHADOWROCKET/2070", "", "", "client:Shadowrocket"},
		{"Mozilla/5.0", "https://A.Example.com:8443", "https://b.example.com/#/plan", "web:a.example.com:8443"},
		{"Mozilla/5.0", "", "https://b.example.com/#/plan", "web:b.example.com"},
		{"Mozilla/5.0", "null", "", ""},
		{"", "", "", ""},
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "/api/v1/user/order/save", nil)
		r.Header.Set("User-Agent", c.ua)
		r.Header.Set("Origin", c.origin)
		r.Header.Set("Referer", c.referer)
		if got := RequestSource(r, rules); got != c.want {
			t.Errorf("UA=%q Origin=%q Referer=%q：got %q，want %q", c.ua, c.origin, c.referer, got, c.want)
		}
	}
	// 规则格式错误时只按域名识别
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("User-Agent", "clash-verge")
	r.Header.Set("Origin", "https://a.example.com")
	if got := RequestSource(r, "bad line"); got != "web:a.example.com" {
		t.Errorf("规则无效时应按域名识别：%q", got)
	}
	if got := truncateRunes(strings.Repeat("长", 300), 255); len([]rune(got)) != 255 {
		t.Errorf("来源应截断到 255 个字符：%d", len([]rune(got)))
	}
}

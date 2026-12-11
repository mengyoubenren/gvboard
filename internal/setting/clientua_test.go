package setting

import (
	"fmt"
	"strings"
	"testing"
)

func TestClientUA(t *testing.T) {
	rules, err := ParseClientUA(" Clash Verge = clash-verge \r\n\nSR=Shadowrocket\n")
	if err != nil || len(rules) != 2 || rules[0] != (ClientUA{"Clash Verge", "clash-verge"}) {
		t.Fatalf("解析结果不正确：%+v %v", rules, err)
	}
	if got := MatchClientUA(rules, "ShadowRocket/2070 CFNetwork"); got != "SR" {
		t.Fatalf("应不区分大小写匹配：%q", got)
	}
	if got := MatchClientUA(rules, "Mozilla/5.0"); got != "" {
		t.Fatalf("不应匹配：%q", got)
	}
	if err := validateClientUA(""); err != nil {
		t.Fatalf("空设置应有效：%v", err)
	}
	bad := []string{
		"no-separator",
		"=keyword",
		"name=",
		strings.Repeat("名", 33) + "=k",
		"n=" + strings.Repeat("k", 129),
		strings.Repeat("a=b\n", maxClientUA+1),
	}
	for _, s := range bad {
		if err := validateClientUA(s); err == nil {
			t.Errorf("应校验失败：%q", s)
		}
	}
	if err := validateClientUA(fmt.Sprintf("%s=%s", strings.Repeat("名", 32), strings.Repeat("k", 128))); err != nil {
		t.Errorf("边界长度应有效：%v", err)
	}
}

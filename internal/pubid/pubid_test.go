package pubid

import "testing"

func TestRoundTrip(t *testing.T) {
	Init("test-key")
	seen := map[int64]bool{}
	for id := int64(1); id <= 20000; id++ {
		v := Encode(Subscription, id)
		if v <= 0 || v >= limit || seen[v] {
			t.Fatalf("编号 %d → %d 超出范围或重复", id, v)
		}
		seen[v] = true
		if got, ok := Decode(Subscription, v); !ok || got != id {
			t.Fatalf("解码 %d 应得到 %d，实际 %d", v, id, got)
		}
	}
	for _, id := range []int64{maxID, maxID - 1} {
		if got, ok := Decode(Subscription, Encode(Subscription, id)); !ok || got != id {
			t.Fatalf("边界 ID %d 往返失败：%d", id, got)
		}
	}
	for _, id := range []int64{maxID + 1, limit - 1} {
		if _, ok := Decode(Subscription, Encode(Subscription, id)); ok {
			t.Fatalf("超过 32 位有符号整数的 ID %d 不应解码成功", id)
		}
	}
}

func TestDecodeRange(t *testing.T) {
	Init("test-key")
	valid := 0
	for v := int64(1); v < limit; v += 21473 {
		id, ok := Decode(Subscription, v)
		if ok {
			valid++
			if id <= 0 || id > maxID {
				t.Fatalf("编号 %d 解出越界 ID %d", v, id)
			}
		}
	}
	if valid == 0 {
		t.Fatal("应有可解码的编号")
	}
}

func TestNotSequential(t *testing.T) {
	Init("test-key")
	a, b := Encode(Subscription, 100), Encode(Subscription, 101)
	if d := a - b; d > -1000 && d < 1000 {
		t.Fatalf("相邻 ID 的编号不应接近：%d %d", a, b)
	}
	if Encode(Kind("other"), 100) == a {
		t.Fatal("不同类别应使用不同的密钥")
	}
	Init("another-key")
	if Encode(Subscription, 100) == a {
		t.Fatal("不同站点密钥应得到不同编号")
	}
}

func TestInvalid(t *testing.T) {
	for _, v := range []int64{0, -1, limit, limit + 5} {
		if _, ok := Decode(Subscription, v); ok {
			t.Errorf("编号 %d 应无效", v)
		}
	}
	if Encode(Subscription, 0) != 0 || EncodePtr(Subscription, nil) != nil {
		t.Error("空 ID 应原样返回")
	}
}

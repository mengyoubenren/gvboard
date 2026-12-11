// Package pubid 用户端看到的订阅编号（决策 D99）。
//
// 数据库中的自增 ID 会暴露全站订阅数。用户端接口的进出口用站点密钥把 ID 可逆地映射为
// 1～2³²-1 内看起来随机的整数（32 位 Feistel 置换），仍是整数，网址、前端与原版客户端的兼容接口不需要改类型。
// 没有密钥无法推算真实 ID，相邻 ID 的编号没有规律；每个类别使用不同的派生密钥。管理端仍使用真实 ID。
package pubid

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"sync"
)

// Kind 编号类别。
type Kind string

// Subscription 订阅编号。
const Subscription Kind = "subscription"

const (
	rounds = 8
	limit  = 1 << 32 // 编号与可映射的 ID 都小于该值
	// maxID 数据库 ID 列为 32 位有符号整数，解码结果超过该值的编号无效
	// （否则 PostgreSQL 查询报 integer out of range）。
	maxID = 1<<31 - 1
)

var (
	mu   sync.RWMutex
	keys = map[Kind][rounds]uint32{}
	seed = []byte("gvboard")
)

// Init 设置站点密钥（应用启动时调用一次）。未调用时使用内置密钥，只用于测试。
func Init(secret string) {
	mu.Lock()
	defer mu.Unlock()
	seed = []byte("gvboard:" + secret)
	keys = map[Kind][rounds]uint32{}
}

func roundKeys(k Kind) [rounds]uint32 {
	mu.RLock()
	rk, ok := keys[k]
	mu.RUnlock()
	if ok {
		return rk
	}
	mu.Lock()
	defer mu.Unlock()
	h := hmac.New(sha256.New, seed)
	h.Write([]byte("pubid:" + string(k)))
	sum := h.Sum(nil)
	for i := range rk {
		rk[i] = binary.BigEndian.Uint32(sum[i*4:])
	}
	keys[k] = rk
	return rk
}

// mix murmur3 的 32 位收尾混合。
func mix(x uint32) uint32 {
	x ^= x >> 16
	x *= 0x85ebca6b
	x ^= x >> 13
	x *= 0xc2b2ae35
	x ^= x >> 16
	return x
}

func encrypt(rk [rounds]uint32, v uint32) uint32 {
	l, r := uint16(v>>16), uint16(v)
	for i := 0; i < rounds; i++ {
		l, r = r, l^uint16(mix(uint32(r)^rk[i]))
	}
	return uint32(l)<<16 | uint32(r)
}

func decrypt(rk [rounds]uint32, v uint32) uint32 {
	l, r := uint16(v>>16), uint16(v)
	for i := rounds - 1; i >= 0; i-- {
		l, r = r^uint16(mix(uint32(l)^rk[i])), l
	}
	return uint32(l)<<16 | uint32(r)
}

// Encode 真实 ID → 用户端编号。ID 不在 1～2³²-1 时原样返回（不会出现）。
func Encode(k Kind, id int64) int64 {
	if id <= 0 || id >= limit {
		return id
	}
	rk := roundKeys(k)
	v := encrypt(rk, uint32(id))
	for v == 0 { // 0 不是有效编号，继续置换直到落在 1～2³²-1（cycle walking，仍是一一对应）
		v = encrypt(rk, v)
	}
	return int64(v)
}

// Decode 用户端编号 → 真实 ID，编号不在有效范围或解出的 ID 超过 maxID 时返回 false。
// 有效编号解出的 ID 不一定存在，调用方仍须校验归属。
func Decode(k Kind, v int64) (int64, bool) {
	if v <= 0 || v >= limit {
		return 0, false
	}
	rk := roundKeys(k)
	id := decrypt(rk, uint32(v))
	for id == 0 {
		id = decrypt(rk, id)
	}
	if id > maxID {
		return 0, false
	}
	return int64(id), true
}

// EncodePtr 可为空的 ID。
func EncodePtr(k Kind, id *int64) *int64 {
	if id == nil {
		return nil
	}
	v := Encode(k, *id)
	return &v
}

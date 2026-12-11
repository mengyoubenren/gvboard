package plugin

import "gvboard/internal/pubid"

// PublicSubscriptionID 订阅数据库 ID 转为用户端看到的订阅编号。
// 用户端不显示订阅的数据库 ID（避免暴露全站订阅数量），插件路由把订阅 ID 返回给用户前须转换。
func PublicSubscriptionID(id int64) int64 { return pubid.Encode(pubid.Subscription, id) }

// RealSubscriptionID 用户传入的订阅编号还原为数据库 ID，编号无效时 ok 为 false。
func RealSubscriptionID(v int64) (id int64, ok bool) { return pubid.Decode(pubid.Subscription, v) }

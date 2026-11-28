# go-cache

[![CI](https://github.com/itmisx/go-cache/actions/workflows/ci.yml/badge.svg)](https://github.com/itmisx/go-cache/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/itmisx/go-cache.svg)](https://pkg.go.dev/github.com/itmisx/go-cache)
[![Go Report Card](https://goreportcard.com/badge/github.com/itmisx/go-cache)](https://goreportcard.com/report/github.com/itmisx/go-cache)

一个基于内存的 key/value 的 go 语言存储库，支持 string 和 hash, 类似redis

#### 🚀 安装

`go get -u github.com/itmisx/go-cache`

#### ✨ 特性

- 支持过期回调函数
- 支持哈希字段的过期时间设置
- 零外部依赖（仅依赖同作者的 timewheel）

#### 🏗️ 使用场景

主要用在单机或本地缓存场景

#### ⚠️ 重要语义

使用前请先了解这几条，它们决定了缓存的行为边界：

| 行为                 | 说明                                                                                                                                      |
| -------------------- | ----------------------------------------------------------------------------------------------------------------------------------------- |
| **过期精度**         | 由时间轮驱动，槽位 1 秒。TTL 会被向上取整到整秒并额外加 1 秒，因此**不会提前过期，但可能最多多存活 1 秒**。TTL 小于 1 秒的键最多存活 2 秒 |
| **写入清除 TTL**     | `Set` / `HSet` / `HMSet` 会替换掉旧的 TTL 和过期回调。传入非正数的 expiration 等于「永不过期」，而不是「沿用旧的 TTL」                    |
| **类型隔离**         | 普通值和 hash 互不相通。`Get` 读不到 hash，`HGet` / `HGetAll` / `HSet` 也操作不了普通值——即使存进去的值本身就是 `map[string]interface{}`  |
| **回调触发条件**     | 只有「过期」才触发回调。`Del` / `HDel` 的显式删除不触发                                                                                   |
| **回调执行方式**     | 在独立 goroutine 中执行，不持有缓存锁，所以回调里可以安全地再调用缓存。回调 panic 会被捕获并打日志，不会导致进程退出                      |
| **HGetAll 返回副本** | 返回的 map 是浅拷贝，调用方可以随意读写。map 里的 value 本身不拷贝                                                                        |
| **值不拷贝**         | 存入的值原样保存。存入可变对象时，调用方和缓存共享同一份数据                                                                              |
| **无容量上限**       | 没有 LRU/LFU 淘汰，没有设置 TTL 的键不会被回收                                                                                            |

#### ✅ 开始使用

- 设置键值，不带过期回调

```go
cache.Set("key1", 1, time.Second*4, nil)
```

- 设置键值，带过期回调

```go
cache.Set("key1", 1, time.Second*4, func(key string, value interface{}) {
    log.Println("callback1", key, value)
})
```

- 设置键值，永不过期

```go
cache.Set("key1", 1, 0, nil)
```

- 设置键的过期时间

```go
// 键不存在时返回 false
success := cache.Expire("key1", time.Second*4)

// 传入 0 或负数表示移除过期时间，变为永不过期；
// 通过 Set 注册的过期回调会保留，后续再设置过期时间时仍然有效
cache.Expire("key1", 0)
```

- 获取键值

```go
// found指示是否存在
value, found := cache.Get("key1")
```

- 删除键

```go
// 返回实际删除的键数量，支持一次删除多个
count := cache.Del("key1", "key2")
```

- 设置 hash，带过期回调

```go
// 过期时间作用于单个字段，而不是整个 hash
cache.HSet("hkey1", "hfield1", 1, time.Second*8, func(key string, field string, value interface{}) {
    log.Println("callback2", key, field, value)
})
```

- 批量设置 hash 字段

```go
// 参数为 field/value 交替出现，field 必须是非空字符串
// 批量写入的字段不带过期时间
success := cache.HMSet("hkey1", "hfield1", 1, "hfield2", "two")
```

- 设置 hash 字段的过期时间

```go
// 字段不存在时返回 false
success := cache.HExpire("hkey1", "hfield1", time.Second*3)

// 传入 0 或负数表示移除该字段的过期时间
cache.HExpire("hkey1", "hfield1", 0)
```

- 获取 hash 值

```go
// found指示是否存在
value, found := cache.HGet("hkey1", "hfield1")
```

- 获取所有的hash值

```go
// 返回的是副本，可以随意读写
val, found := cache.HGetAll("hkey1")
```

- 删除 hash 字段

```go
// count 为实际删除的字段数，success 等价于 count > 0
// 字段全部删完后，整个 hash 会被移除
count, success := cache.HDel("hkey1", "hfield1")
```

#### 🔗 整个 key 过期时的字段回调

对一个 hash 调用 `Expire` 后，key 整体过期时，每个注册过回调的字段都会收到自己的过期回调（携带该字段真实的值）。这样用回调释放资源的代码不会因为 key 整体过期而被跳过。

```go
cache.HSet("hkey1", "hfield1", conn, time.Hour, func(key, field string, value interface{}) {
    value.(*Conn).Close()
})
cache.Expire("hkey1", time.Second*5) // 5 秒后 hfield1 的回调照常触发
```

#### 🧪 测试

```bash
go test -race ./...
```

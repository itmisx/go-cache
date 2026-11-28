package cache

import "time"

// Set stores value under key and reports whether it was stored.
//
// Set replaces the previous entry wholesale: its time to live, its expiration
// callback and, if key held a hash, every per-field timer and callback. A
// non-positive expiration therefore makes key permanent rather than leaving an
// earlier time to live in place.
//
// A positive expiration makes the item expire; see Expire for the resolution
// the cache offers. expirationFunc, when not nil, is called once the item
// expires, in a goroutine of its own. It is not called when the item is
// removed by Del or replaced by another Set.
func Set(key string, value interface{}, expiration time.Duration, expirationFunc func(key string, value interface{})) (success bool) {
	if key == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	c.dropLocked(key)
	c.items[key] = &item{kind: kindValue, value: value}
	if expiration > 0 {
		if expirationFunc != nil {
			c.itemFunc[key] = expirationFunc
		}
		c.addTimerLocked(key, "", expiration)
	}
	return true
}

// Get returns the value stored under key. found is false when key is absent or
// holds a hash; use HGet or HGetAll to read a hash.
func Get(key string) (value interface{}, found bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	it, ok := c.items[key]
	if !ok || it.kind != kindValue {
		return nil, false
	}
	return it.value, true
}

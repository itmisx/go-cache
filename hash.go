package cache

import "time"

// HMSet stores one or more field/value pairs in the hash held at key. values
// must be an even-length run of alternating field names and values, the names
// being non-empty strings.
//
// Fields are written without an expiration, so any time to live and expiration
// callback a field already had is dropped, the way Set replaces an item. HMSet
// fails without writing anything if key holds a plain value or if values is
// malformed.
func HMSet(key string, values ...interface{}) (success bool) {
	if key == "" || len(values) == 0 || len(values)%2 != 0 {
		return false
	}
	// Validate and collect before taking the lock so that a malformed argument
	// list cannot leave a half written hash behind.
	kv := make(map[string]interface{}, len(values)/2)
	for len(values) > 0 {
		field, ok := values[0].(string)
		if !ok || field == "" {
			return false
		}
		kv[field] = values[1]
		values = values[2:]
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	it := c.hashLocked(key)
	if it == nil {
		return false
	}
	for field, value := range kv {
		c.cancelFieldLocked(key, field)
		it.fields[field] = value
	}
	return true
}

// HSet stores value in field of the hash held at key, creating the hash if
// needed, and reports whether it was stored. It fails if key holds a plain
// value.
//
// Writing a field replaces the time to live and expiration callback it had
// before, so a non-positive expiration makes the field permanent.
//
// A positive expiration makes the field expire, not the whole hash; see Expire
// for the resolution the cache offers. expirationFunc, when not nil, is called
// once the field expires, in a goroutine of its own. That includes the field
// disappearing because the whole key expired. It is not called when the field
// is removed by HDel or Del, or replaced by another write.
func HSet(
	key string,
	field string,
	value interface{},
	expiration time.Duration,
	expirationFunc func(key string, field string, value interface{}),
) (success bool) {
	if key == "" || field == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	it := c.hashLocked(key)
	if it == nil {
		return false
	}
	c.cancelFieldLocked(key, field)
	it.fields[field] = value

	if expiration > 0 {
		if expirationFunc != nil {
			if c.itemFieldFunc[key] == nil {
				c.itemFieldFunc[key] = make(map[string]func(key string, field string, value interface{}))
			}
			c.itemFieldFunc[key][field] = expirationFunc
		}
		c.addTimerLocked(key, field, expiration)
	}
	return true
}

// HGetAll returns the fields of the hash held at key. found is false when key
// is absent or holds a plain value.
//
// The returned map is a copy, so the caller may read and modify it freely
// while the cache keeps changing underneath. The values in it are the stored
// values and are not copied.
func HGetAll(key string) (value map[string]interface{}, found bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	it, ok := c.items[key]
	if !ok || it.kind != kindHash {
		return nil, false
	}
	return copyFields(it.fields), true
}

// HGet returns the value of field in the hash held at key. found is false when
// the key or the field is absent, or when key holds a plain value.
func HGet(key string, field string) (value interface{}, found bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	it, ok := c.items[key]
	if !ok || it.kind != kindHash {
		return nil, false
	}
	value, found = it.fields[field]
	return value, found
}

// HDel removes fields from the hash held at key and returns how many of them
// were there, success being count > 0. Expiration callbacks are not run for
// the removed fields. A hash left without fields is removed along with its own
// time to live.
func HDel(key string, fields ...string) (count int64, success bool) {
	if key == "" {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	it, ok := c.items[key]
	if !ok || it.kind != kindHash {
		return 0, false
	}
	for _, field := range fields {
		if _, ok := it.fields[field]; !ok {
			continue
		}
		count++
		delete(it.fields, field)
		c.cancelFieldLocked(key, field)
	}
	if count > 0 && len(it.fields) == 0 {
		c.dropLocked(key)
	}
	return count, count > 0
}

// HExpire replaces the time to live of a single field of the hash held at key
// and reports whether the field was there. An expiration of zero or less
// removes the time to live, making the field permanent; the field's expiration
// callback survives and is used again if a new expiration is set later.
//
// See Expire for the resolution the cache offers.
func HExpire(key string, field string, expiration time.Duration) (success bool) {
	if key == "" || field == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	it, ok := c.items[key]
	if !ok || it.kind != kindHash {
		return false
	}
	if _, ok := it.fields[field]; !ok {
		return false
	}
	c.stopTimerLocked(key, field)
	if expiration > 0 {
		c.addTimerLocked(key, field, expiration)
	}
	return true
}

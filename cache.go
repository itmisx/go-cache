// Package cache is an in-memory key/value store with expiration callbacks and
// Redis-like string and hash operations, meant for single process or local
// caching.
//
// Expiration is driven by a time wheel whose resolution is one second, so a
// TTL is rounded up as described on Expire. Values are stored as given and are
// never copied, so a caller and the cache share any mutable value put in it.
package cache

import (
	"log"
	"math"
	"runtime/debug"
	"strconv"
	"sync"
	"time"

	"github.com/itmisx/timewheel"
)

// kind tells a plain value apart from a hash. Without it a value that happens
// to be a map[string]interface{} would be indistinguishable from a hash, and
// the hash operations would silently reach into it.
type kind uint8

const (
	kindValue kind = iota
	kindHash
)

// item is a single cache entry. Exactly one of value and fields is meaningful,
// depending on kind.
type item struct {
	kind   kind
	value  interface{}
	fields map[string]interface{}
}

// snapshot returns the payload handed to expiration callbacks. A hash is
// copied so that a callback cannot reach into the cache's own map.
func (it *item) snapshot() interface{} {
	if it.kind == kindValue {
		return it.value
	}
	return copyFields(it.fields)
}

type cache struct {
	mu            sync.RWMutex
	items         map[string]*item
	itemFunc      map[string]func(key string, value interface{})
	itemFieldFunc map[string]map[string]func(key string, field string, value interface{})
	// timerSeq maps a live time wheel timer id to the generation that
	// registered it, and doubles as the set of ids the wheel knows about.
	//
	// The generation matters because the wheel runs a fired timer's callback in
	// its own goroutine: by the time the janitor takes c.mu, the entry the
	// timer was created for may already have been overwritten, deleted or
	// given a new TTL. Comparing generations makes the janitor drop such a
	// stale timer instead of deleting whatever took the entry's place.
	//
	// The set matters because the wheel logs a warning when asked to cancel a
	// timer it does not have, which would make every plain Set noisy.
	timerSeq map[string]uint64
	seq      uint64
}

var (
	c = &cache{}
	// slotInterval is the time wheel's resolution. It is captured when the
	// wheel is started because that is the value the wheel keeps using.
	slotInterval time.Duration
)

func init() {
	c.items = make(map[string]*item)
	c.itemFunc = make(map[string]func(key string, value interface{}))
	c.itemFieldFunc = make(map[string]map[string]func(key string, field string, value interface{}))
	c.timerSeq = make(map[string]uint64)

	slotInterval = timewheel.DefaultSlotInterval
	if slotInterval <= 0 {
		// The wheel falls back to one second for a non positive interval.
		slotInterval = time.Second
	}
	timewheel.Start(runJanitor)
}

// timerData is what the time wheel hands back to runJanitor when a timer fires.
type timerData struct {
	key   string
	field string
	seq   uint64
}

// timerID builds the time wheel id of an item (empty field) or of a hash
// field. The key is length prefixed so that no key/field pair can produce the
// same id as another pair.
func timerID(key, field string) string {
	return strconv.Itoa(len(key)) + ":" + key + field
}

// wheelDuration converts a caller supplied TTL into a duration the time wheel
// can represent.
//
// The wheel fires a timer as soon as its slot comes up, and the slot a timer
// lands in is only known to whole slot precision, so asking for exactly the
// requested TTL can expire an entry up to one slot early. The TTL is therefore
// rounded up to a whole number of slots and one extra slot is added: an entry
// lives at least as long as requested, and at most one slot longer.
func wheelDuration(expiration time.Duration) time.Duration {
	slots := int64(expiration) / int64(slotInterval)
	if int64(expiration)%int64(slotInterval) != 0 {
		slots++
	}
	// Keep the multiplication below from overflowing into a negative duration,
	// which the wheel would place in a slot it never reaches.
	if max := math.MaxInt64/int64(slotInterval) - 1; slots > max {
		slots = max
	}
	return time.Duration(slots+1) * slotInterval
}

// addTimerLocked schedules the expiration of an item or hash field, replacing
// any timer the entry already had. The caller must hold c.mu.
func (ca *cache) addTimerLocked(key, field string, expiration time.Duration) {
	id := timerID(key, field)
	ca.seq++
	ca.timerSeq[id] = ca.seq
	timewheel.AddTimer(id, wheelDuration(expiration), timerData{key: key, field: field, seq: ca.seq})
}

// stopTimerLocked cancels the expiration of an item or hash field, leaving any
// expiration callback in place. The caller must hold c.mu.
func (ca *cache) stopTimerLocked(key, field string) {
	id := timerID(key, field)
	if _, ok := ca.timerSeq[id]; !ok {
		return
	}
	delete(ca.timerSeq, id)
	timewheel.StopTimer(id)
}

// claimTimerLocked reports whether a fired timer still refers to the entry it
// was created for, consuming its registration if so. The caller must hold c.mu.
func (ca *cache) claimTimerLocked(d timerData) bool {
	id := timerID(d.key, d.field)
	if seq, ok := ca.timerSeq[id]; !ok || seq != d.seq {
		return false
	}
	delete(ca.timerSeq, id)
	return true
}

// cancelFieldLocked drops a hash field's timer and expiration callback. The
// caller must hold c.mu.
func (ca *cache) cancelFieldLocked(key, field string) {
	ca.stopTimerLocked(key, field)
	if _, ok := ca.itemFieldFunc[key]; !ok {
		return
	}
	delete(ca.itemFieldFunc[key], field)
	if len(ca.itemFieldFunc[key]) == 0 {
		delete(ca.itemFieldFunc, key)
	}
}

// dropLocked removes an item along with every timer and callback it owns, and
// reports whether it was there. It is the single place that knows what an item
// owns, so that deleting, overwriting and expiring a key cannot drift apart
// and leak timers or callbacks. The caller must hold c.mu.
func (ca *cache) dropLocked(key string) (existed bool) {
	it, ok := ca.items[key]
	if !ok {
		return false
	}
	if it.kind == kindHash {
		for field := range it.fields {
			ca.cancelFieldLocked(key, field)
		}
		// The loop clears the callbacks field by field; drop the map itself in
		// case anything was left outside it.fields.
		delete(ca.itemFieldFunc, key)
	}
	delete(ca.items, key)
	ca.stopTimerLocked(key, "")
	delete(ca.itemFunc, key)
	return true
}

// hashLocked returns the hash held at key, creating it when key is absent, and
// nil when key holds a plain value. Nothing is created in the latter case, so
// a failing hash operation never disturbs an existing value. The caller must
// hold c.mu.
func (ca *cache) hashLocked(key string) *item {
	if it, ok := ca.items[key]; ok {
		if it.kind != kindHash {
			return nil
		}
		return it
	}
	it := &item{kind: kindHash, fields: make(map[string]interface{})}
	ca.items[key] = it
	return it
}

// copyFields returns a shallow copy of a hash's fields.
func copyFields(fields map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(fields))
	for field, value := range fields {
		out[field] = value
	}
	return out
}

// Expire replaces the time to live of key and reports whether key was there.
//
// An expiration of zero or less removes the time to live, making key permanent.
// The expiration callback registered with Set belongs to the item rather than
// to the time to live, so it survives both and is used again if a new
// expiration is set later.
//
// Expiration runs on a time wheel with a one second resolution. The requested
// duration is rounded up to a whole number of seconds and one more second is
// added, so an item never expires early but may outlive its time to live by up
// to a second; a sub-second time to live keeps the item for up to two seconds.
func Expire(key string, expiration time.Duration) (success bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.items[key]; !ok {
		return false
	}
	c.stopTimerLocked(key, "")
	if expiration > 0 {
		c.addTimerLocked(key, "", expiration)
	}
	return true
}

// Del removes keys and returns how many of them were there. Expiration
// callbacks are not run for what Del removes, neither for items nor for the
// fields of a removed hash.
func Del(keys ...string) (success int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var count int64
	for _, key := range keys {
		if c.dropLocked(key) {
			count++
		}
	}
	return count
}

// runJanitor removes the entry whose timer just fired. The time wheel calls it
// from a goroutine of its own.
func runJanitor(data interface{}) {
	d, ok := data.(timerData)
	if !ok {
		return
	}
	if d.field == "" {
		expireItem(d)
		return
	}
	expireField(d)
}

// expireItem removes a whole key. A hash expiring this way runs the expiration
// callbacks of the fields that had one: the fields are gone, so a callback
// meant to release what a field referenced still has to run.
func expireItem(d timerData) {
	c.mu.Lock()
	if !c.claimTimerLocked(d) {
		c.mu.Unlock()
		return
	}
	it, ok := c.items[d.key]
	if !ok {
		c.mu.Unlock()
		return
	}
	// Collect the callbacks before the maps are touched, and run them once the
	// lock is gone so that a callback can call back into the cache.
	pending := c.pendingCallbacksLocked(d.key, it)
	c.dropLocked(d.key)
	c.mu.Unlock()

	runCallbacks(pending)
}

// expireField removes a single hash field, and the hash itself once its last
// field is gone.
func expireField(d timerData) {
	c.mu.Lock()
	if !c.claimTimerLocked(d) {
		c.mu.Unlock()
		return
	}
	it, ok := c.items[d.key]
	if !ok || it.kind != kindHash {
		c.mu.Unlock()
		return
	}
	value, ok := it.fields[d.field]
	if !ok {
		c.mu.Unlock()
		return
	}
	callback := c.itemFieldFunc[d.key][d.field]
	delete(it.fields, d.field)
	c.cancelFieldLocked(d.key, d.field)
	if len(it.fields) == 0 {
		c.dropLocked(d.key)
	}
	c.mu.Unlock()

	if callback != nil {
		key, field := d.key, d.field
		runCallbacks([]func(){func() { callback(key, field, value) }})
	}
}

// pendingCallbacksLocked returns the expiration callbacks owed by removing key,
// already bound to the values they have to report. The caller must hold c.mu.
func (ca *cache) pendingCallbacksLocked(key string, it *item) []func() {
	var out []func()
	if fn, ok := ca.itemFunc[key]; ok && fn != nil {
		value := it.snapshot()
		out = append(out, func() { fn(key, value) })
	}
	if it.kind != kindHash {
		return out
	}
	for field, value := range it.fields {
		fn := ca.itemFieldFunc[key][field]
		if fn == nil {
			continue
		}
		field, value := field, value
		out = append(out, func() { fn(key, field, value) })
	}
	return out
}

// runCallbacks runs expiration callbacks outside the cache lock, each in its
// own goroutine so that a slow one cannot hold up the others. A callback comes
// from the caller, so a panic in one is logged rather than left to take the
// process down.
func runCallbacks(callbacks []func()) {
	for _, fn := range callbacks {
		fn := fn
		go func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("go-cache: expiration callback panicked: %v\n%s", r, debug.Stack())
				}
			}()
			fn()
		}()
	}
}

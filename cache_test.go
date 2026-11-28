package cache

import (
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"
)

// The time wheel resolves expiration to one second slots and deliberately adds
// one slot, so a one second time to live fires somewhere in [1s, 2s). Tests
// check liveness well before that window and expiry well after it.
const (
	ttl        = time.Second
	withinTTL  = 500 * time.Millisecond
	beyondTTL  = 2500 * time.Millisecond
	settleTime = 200 * time.Millisecond
)

func assertValue(t *testing.T, key string, want interface{}) {
	t.Helper()
	got, found := Get(key)
	if !found {
		t.Fatalf("Get(%q): not found, want %v", key, want)
	}
	if got != want {
		t.Fatalf("Get(%q) = %v, want %v", key, got, want)
	}
}

func assertAbsent(t *testing.T, key string) {
	t.Helper()
	if got, found := Get(key); found {
		t.Fatalf("Get(%q) = %v, true; want not found", key, got)
	}
}

func assertField(t *testing.T, key, field string, want interface{}) {
	t.Helper()
	got, found := HGet(key, field)
	if !found {
		t.Fatalf("HGet(%q, %q): not found, want %v", key, field, want)
	}
	if got != want {
		t.Fatalf("HGet(%q, %q) = %v, want %v", key, field, got, want)
	}
}

func assertFieldAbsent(t *testing.T, key, field string) {
	t.Helper()
	if got, found := HGet(key, field); found {
		t.Fatalf("HGet(%q, %q) = %v, true; want not found", key, field, got)
	}
}

// ---------------------------------------------------------------- string ----

func TestSetGet(t *testing.T) {
	tests := []struct {
		name  string
		value interface{}
	}{
		{"int", 1},
		{"string", "v"},
		{"nil", nil},
		{"bool", false},
		{"struct", struct{ A int }{3}},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			key := "TestSetGet/" + tt.name
			if !Set(key, tt.value, 0, nil) {
				t.Fatal("Set returned false")
			}
			got, found := Get(key)
			if !found {
				t.Fatal("Get: not found")
			}
			if got != tt.value {
				t.Fatalf("Get = %v, want %v", got, tt.value)
			}
			Del(key)
		})
	}
}

func TestSetRejectsEmptyKey(t *testing.T) {
	if Set("", 1, 0, nil) {
		t.Fatal("Set with an empty key returned true")
	}
}

func TestGetMissingKey(t *testing.T) {
	assertAbsent(t, "TestGetMissingKey")
}

// Overwriting used to leave the previous time to live armed, so a value stored
// without an expiration was deleted anyway.
func TestSetClearsPreviousTTL(t *testing.T) {
	t.Parallel()
	key := "TestSetClearsPreviousTTL"
	Set(key, 1, ttl, nil)
	time.Sleep(withinTTL)
	Set(key, 2, 0, nil)

	time.Sleep(beyondTTL)
	assertValue(t, key, 2)
	Del(key)
}

// The stale time to live also used to fire its callback, reporting the value
// that had replaced the expired one.
func TestSetDoesNotFirePreviousCallback(t *testing.T) {
	t.Parallel()
	key := "TestSetDoesNotFirePreviousCallback"
	fired := make(chan interface{}, 1)
	Set(key, 1, ttl, func(_ string, value interface{}) { fired <- value })
	time.Sleep(withinTTL)
	Set(key, 2, 0, nil)

	time.Sleep(beyondTTL)
	select {
	case value := <-fired:
		t.Fatalf("callback of the replaced item fired with %v", value)
	default:
	}
	Del(key)
}

func TestSetReplacesHash(t *testing.T) {
	key := "TestSetReplacesHash"
	HSet(key, "f1", 1, 0, nil)
	Set(key, "plain", 0, nil)

	assertValue(t, key, "plain")
	assertFieldAbsent(t, key, "f1")
	if _, found := HGetAll(key); found {
		t.Fatal("HGetAll found a hash where a plain value was stored")
	}
	Del(key)
}

func TestSetExpiresAndFiresCallback(t *testing.T) {
	t.Parallel()
	key := "TestSetExpiresAndFiresCallback"
	type call struct {
		key   string
		value interface{}
	}
	fired := make(chan call, 1)
	Set(key, 7, ttl, func(k string, value interface{}) { fired <- call{k, value} })

	time.Sleep(withinTTL)
	assertValue(t, key, 7)

	time.Sleep(beyondTTL)
	assertAbsent(t, key)
	select {
	case got := <-fired:
		if got.key != key || got.value != 7 {
			t.Fatalf("callback got (%q, %v), want (%q, 7)", got.key, got.value, key)
		}
	case <-time.After(time.Second):
		t.Fatal("expiration callback never fired")
	}
}

// A sub-second time to live used to land in the slot the wheel had just
// handled, so it only expired once the wheel came back round, about a minute
// later.
func TestSubSecondTTLExpires(t *testing.T) {
	t.Parallel()
	key := "TestSubSecondTTLExpires"
	Set(key, 1, 10*time.Millisecond, nil)

	time.Sleep(beyondTTL)
	assertAbsent(t, key)
}

func TestTTLDoesNotExpireEarly(t *testing.T) {
	t.Parallel()
	key := "TestTTLDoesNotExpireEarly"
	Set(key, 1, 2*time.Second, nil)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, found := Get(key); !found {
			t.Fatalf("item expired after %v, want at least 2s", 2*time.Second-time.Until(deadline))
		}
		time.Sleep(50 * time.Millisecond)
	}
	Del(key)
}

func TestSetNonPositiveExpirationIsPermanent(t *testing.T) {
	t.Parallel()
	for _, expiration := range []time.Duration{0, -time.Second} {
		key := fmt.Sprintf("TestSetNonPositiveExpirationIsPermanent/%v", expiration)
		Set(key, 1, expiration, nil)
		defer Del(key)
	}
	time.Sleep(beyondTTL)
	for _, expiration := range []time.Duration{0, -time.Second} {
		assertValue(t, fmt.Sprintf("TestSetNonPositiveExpirationIsPermanent/%v", expiration), 1)
	}
}

// ---------------------------------------------------------------- expire ----

func TestExpire(t *testing.T) {
	t.Parallel()
	key := "TestExpire"
	Set(key, 1, 0, nil)
	if !Expire(key, ttl) {
		t.Fatal("Expire returned false for an existing key")
	}

	time.Sleep(withinTTL)
	assertValue(t, key, 1)

	time.Sleep(beyondTTL)
	assertAbsent(t, key)
}

func TestExpireMissingKey(t *testing.T) {
	if Expire("TestExpireMissingKey", ttl) {
		t.Fatal("Expire returned true for a missing key")
	}
}

// A non-positive expiration used to report success while doing nothing, so the
// time to live already in place stayed armed.
func TestExpireNonPositiveRemovesTTL(t *testing.T) {
	t.Parallel()
	key := "TestExpireNonPositiveRemovesTTL"
	Set(key, 1, ttl, nil)
	if !Expire(key, 0) {
		t.Fatal("Expire returned false for an existing key")
	}

	time.Sleep(beyondTTL)
	assertValue(t, key, 1)
	Del(key)
}

func TestExpireKeepsCallback(t *testing.T) {
	t.Parallel()
	key := "TestExpireKeepsCallback"
	fired := make(chan interface{}, 1)
	Set(key, 1, time.Hour, func(_ string, value interface{}) { fired <- value })
	Expire(key, ttl)

	time.Sleep(beyondTTL)
	select {
	case value := <-fired:
		if value != 1 {
			t.Fatalf("callback got %v, want 1", value)
		}
	case <-time.After(time.Second):
		t.Fatal("callback was dropped by Expire")
	}
}

// Expiring a whole hash used to leave its per-field timers armed. They fired
// later against a key that was already gone, so the callback reported a nil
// value and the registrations leaked until then.
func TestExpireHashFiresFieldCallbacks(t *testing.T) {
	t.Parallel()
	key := "TestExpireHashFiresFieldCallbacks"
	type call struct {
		field string
		value interface{}
	}
	fired := make(chan call, 2)
	record := func(_ string, field string, value interface{}) { fired <- call{field, value} }
	HSet(key, "f1", "v1", time.Hour, record)
	HSet(key, "f2", "v2", time.Hour, record)
	Expire(key, ttl)

	time.Sleep(beyondTTL)
	assertFieldAbsent(t, key, "f1")
	assertFieldAbsent(t, key, "f2")

	got := map[string]interface{}{}
	for i := 0; i < 2; i++ {
		select {
		case call := <-fired:
			got[call.field] = call.value
		case <-time.After(time.Second):
			t.Fatalf("only %d of 2 field callbacks fired", i)
		}
	}
	for field, want := range map[string]interface{}{"f1": "v1", "f2": "v2"} {
		if got[field] != want {
			t.Errorf("callback for %q got %v, want %v", field, got[field], want)
		}
	}
	assertNoLeakedState(t, key)
}

// ------------------------------------------------------------------- del ----

func TestDel(t *testing.T) {
	Set("TestDel/a", 1, 0, nil)
	HSet("TestDel/b", "f1", 1, 0, nil)

	if got := Del("TestDel/a", "TestDel/b", "TestDel/missing"); got != 2 {
		t.Fatalf("Del = %d, want 2", got)
	}
	assertAbsent(t, "TestDel/a")
	assertFieldAbsent(t, "TestDel/b", "f1")
}

func TestDelDoesNotFireCallbacks(t *testing.T) {
	t.Parallel()
	key := "TestDelDoesNotFireCallbacks"
	fired := make(chan string, 2)
	Set(key+"/value", 1, time.Hour, func(k string, _ interface{}) { fired <- k })
	HSet(key+"/hash", "f1", 1, time.Hour, func(k string, _ string, _ interface{}) { fired <- k })
	Del(key+"/value", key+"/hash")

	time.Sleep(beyondTTL)
	select {
	case k := <-fired:
		t.Fatalf("Del fired the expiration callback of %q", k)
	default:
	}
}

// Deleting a key has to take its timers and callbacks with it, or a later key
// of the same name inherits them.
func TestDelReleasesTimersAndCallbacks(t *testing.T) {
	key := "TestDelReleasesTimersAndCallbacks"
	Set(key, 1, time.Hour, func(string, interface{}) {})
	HSet(key+"/hash", "f1", 1, time.Hour, func(string, string, interface{}) {})
	Del(key, key+"/hash")

	assertNoLeakedState(t, key)
	assertNoLeakedState(t, key+"/hash")
}

// ------------------------------------------------------------------ hash ----

func TestHSetHGet(t *testing.T) {
	key := "TestHSetHGet"
	if !HSet(key, "f1", 1, 0, nil) {
		t.Fatal("HSet returned false")
	}
	assertField(t, key, "f1", 1)
	assertFieldAbsent(t, key, "missing")
	assertFieldAbsent(t, "TestHSetHGet/missing", "f1")
	Del(key)
}

func TestHSetRejectsEmptyKeyOrField(t *testing.T) {
	if HSet("", "f1", 1, 0, nil) {
		t.Error("HSet with an empty key returned true")
	}
	if HSet("TestHSetRejectsEmptyKeyOrField", "", 1, 0, nil) {
		t.Error("HSet with an empty field returned true")
	}
	if _, found := HGetAll("TestHSetRejectsEmptyKeyOrField"); found {
		t.Error("a rejected HSet created the hash anyway")
	}
}

func TestHSetFieldExpiresLeavingTheHash(t *testing.T) {
	t.Parallel()
	key := "TestHSetFieldExpiresLeavingTheHash"
	HSet(key, "keep", "v", 0, nil)
	HSet(key, "go", "v", ttl, nil)

	time.Sleep(withinTTL)
	assertField(t, key, "go", "v")

	time.Sleep(beyondTTL)
	assertFieldAbsent(t, key, "go")
	assertField(t, key, "keep", "v")
	Del(key)
}

func TestHSetLastFieldExpiryRemovesHash(t *testing.T) {
	t.Parallel()
	key := "TestHSetLastFieldExpiryRemovesHash"
	HSet(key, "f1", "v", ttl, nil)

	time.Sleep(beyondTTL)
	if _, found := HGetAll(key); found {
		t.Fatal("HGetAll found a hash whose last field had expired")
	}
	assertNoLeakedState(t, key)
}

// Writing a field has to drop the time to live it had, the same way Set does.
func TestHSetClearsPreviousFieldTTL(t *testing.T) {
	t.Parallel()
	key := "TestHSetClearsPreviousFieldTTL"
	HSet(key, "f1", 1, ttl, nil)
	time.Sleep(withinTTL)
	HSet(key, "f1", 2, 0, nil)

	time.Sleep(beyondTTL)
	assertField(t, key, "f1", 2)
	Del(key)
}

func TestHSetFailsOnPlainValue(t *testing.T) {
	key := "TestHSetFailsOnPlainValue"
	Set(key, "plain", 0, nil)
	if HSet(key, "f1", 1, 0, nil) {
		t.Fatal("HSet wrote a field into a plain value")
	}
	assertValue(t, key, "plain")
	Del(key)
}

func TestHMSet(t *testing.T) {
	key := "TestHMSet"
	if !HMSet(key, "f1", 1, "f2", "two") {
		t.Fatal("HMSet returned false")
	}
	assertField(t, key, "f1", 1)
	assertField(t, key, "f2", "two")
	Del(key)
}

func TestHMSetRejectsMalformedArguments(t *testing.T) {
	tests := []struct {
		name   string
		key    string
		values []interface{}
	}{
		{"empty key", "", []interface{}{"f1", 1}},
		{"no values", "k", nil},
		{"odd length", "k", []interface{}{"f1", 1, "f2"}},
		{"non string field", "k", []interface{}{1, 1}},
		{"empty field", "k", []interface{}{"", 1}},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			key := "TestHMSetRejectsMalformedArguments/" + tt.name
			if tt.key == "" {
				key = ""
			}
			if HMSet(key, tt.values...) {
				t.Fatal("HMSet returned true")
			}
			if _, found := HGetAll(key); found {
				t.Fatal("a rejected HMSet created the hash anyway")
			}
		})
	}
}

func TestHMSetDoesNotWritePartiallyOnTypeMismatch(t *testing.T) {
	key := "TestHMSetDoesNotWritePartiallyOnTypeMismatch"
	Set(key, "plain", 0, nil)
	if HMSet(key, "f1", 1, "f2", 2) {
		t.Fatal("HMSet wrote fields into a plain value")
	}
	assertValue(t, key, "plain")
	Del(key)
}

func TestHMSetClearsFieldTTL(t *testing.T) {
	t.Parallel()
	key := "TestHMSetClearsFieldTTL"
	HSet(key, "f1", 1, ttl, nil)
	time.Sleep(withinTTL)
	HMSet(key, "f1", 2)

	time.Sleep(beyondTTL)
	assertField(t, key, "f1", 2)
	Del(key)
}

// HGetAll used to hand out the cache's own map, so a caller could change the
// cache without holding its lock, and merely reading the result raced with the
// janitor deleting an expired field.
func TestHGetAllReturnsACopy(t *testing.T) {
	key := "TestHGetAllReturnsACopy"
	HSet(key, "f1", 1, 0, nil)

	got, found := HGetAll(key)
	if !found {
		t.Fatal("HGetAll: not found")
	}
	got["injected"] = 2
	delete(got, "f1")

	assertFieldAbsent(t, key, "injected")
	assertField(t, key, "f1", 1)
	Del(key)
}

func TestHGetAllMissingOrPlain(t *testing.T) {
	if _, found := HGetAll("TestHGetAllMissingOrPlain/missing"); found {
		t.Error("HGetAll found a missing key")
	}
	Set("TestHGetAllMissingOrPlain/plain", "v", 0, nil)
	if _, found := HGetAll("TestHGetAllMissingOrPlain/plain"); found {
		t.Error("HGetAll read a plain value as a hash")
	}
	Del("TestHGetAllMissingOrPlain/plain")
}

func TestHDel(t *testing.T) {
	key := "TestHDel"
	HMSet(key, "f1", 1, "f2", 2, "f3", 3)

	count, ok := HDel(key, "f1", "f2", "missing")
	if count != 2 || !ok {
		t.Fatalf("HDel = (%d, %v), want (2, true)", count, ok)
	}
	assertFieldAbsent(t, key, "f1")
	assertField(t, key, "f3", 3)
	Del(key)
}

func TestHDelNothingRemoved(t *testing.T) {
	key := "TestHDelNothingRemoved"
	HSet(key, "f1", 1, 0, nil)

	// Removing nothing must leave the hash alone; it used to be dropped.
	if count, ok := HDel(key, "missing"); count != 0 || ok {
		t.Fatalf("HDel = (%d, %v), want (0, false)", count, ok)
	}
	if count, ok := HDel(key); count != 0 || ok {
		t.Fatalf("HDel with no fields = (%d, %v), want (0, false)", count, ok)
	}
	assertField(t, key, "f1", 1)

	if count, ok := HDel("", "f1"); count != 0 || ok {
		t.Fatalf("HDel with an empty key = (%d, %v), want (0, false)", count, ok)
	}
	if count, ok := HDel("TestHDelNothingRemoved/missing", "f1"); count != 0 || ok {
		t.Fatalf("HDel on a missing key = (%d, %v), want (0, false)", count, ok)
	}
	Del(key)
}

// Emptying a hash has to release the key's own time to live too, which the old
// code left armed.
func TestHDelEmptiedHashReleasesState(t *testing.T) {
	key := "TestHDelEmptiedHashReleasesState"
	HSet(key, "f1", 1, time.Hour, func(string, string, interface{}) {})
	Expire(key, time.Hour)

	if count, ok := HDel(key, "f1"); count != 1 || !ok {
		t.Fatalf("HDel = (%d, %v), want (1, true)", count, ok)
	}
	if _, found := HGetAll(key); found {
		t.Fatal("HGetAll found a hash emptied by HDel")
	}
	assertNoLeakedState(t, key)
}

func TestHExpire(t *testing.T) {
	t.Parallel()
	key := "TestHExpire"
	HSet(key, "f1", 1, 0, nil)
	HSet(key, "f2", 2, 0, nil)
	if !HExpire(key, "f1", ttl) {
		t.Fatal("HExpire returned false for an existing field")
	}

	time.Sleep(withinTTL)
	assertField(t, key, "f1", 1)

	time.Sleep(beyondTTL)
	assertFieldAbsent(t, key, "f1")
	assertField(t, key, "f2", 2)
	Del(key)
}

func TestHExpireMissing(t *testing.T) {
	key := "TestHExpireMissing"
	HSet(key, "f1", 1, 0, nil)
	Set(key+"/plain", "v", 0, nil)

	if HExpire("", "f1", ttl) {
		t.Error("HExpire with an empty key returned true")
	}
	if HExpire(key, "", ttl) {
		t.Error("HExpire with an empty field returned true")
	}
	if HExpire(key, "missing", ttl) {
		t.Error("HExpire returned true for a missing field")
	}
	if HExpire(key+"/missing", "f1", ttl) {
		t.Error("HExpire returned true for a missing key")
	}
	if HExpire(key+"/plain", "f1", ttl) {
		t.Error("HExpire returned true for a plain value")
	}
	Del(key, key+"/plain")
}

func TestHExpireNonPositiveRemovesTTL(t *testing.T) {
	t.Parallel()
	key := "TestHExpireNonPositiveRemovesTTL"
	HSet(key, "f1", 1, ttl, nil)
	if !HExpire(key, "f1", 0) {
		t.Fatal("HExpire returned false for an existing field")
	}

	time.Sleep(beyondTTL)
	assertField(t, key, "f1", 1)
	Del(key)
}

// ------------------------------------------------------- type isolation ----

// A plain value that happens to be a map used to be readable, and writable, as
// a hash.
func TestPlainMapIsNotAHash(t *testing.T) {
	key := "TestPlainMapIsNotAHash"
	stored := map[string]interface{}{"f1": 1}
	Set(key, stored, 0, nil)

	if value, found := HGet(key, "f1"); found {
		t.Errorf("HGet read a plain map as a hash: %v", value)
	}
	if _, found := HGetAll(key); found {
		t.Error("HGetAll read a plain map as a hash")
	}
	if HSet(key, "f2", 2, 0, nil) {
		t.Error("HSet wrote a field into a plain map")
	}
	if HMSet(key, "f2", 2) {
		t.Error("HMSet wrote a field into a plain map")
	}
	if count, ok := HDel(key, "f1"); ok || count != 0 {
		t.Errorf("HDel = (%d, %v) on a plain map, want (0, false)", count, ok)
	}
	if len(stored) != 1 {
		t.Errorf("the stored map was modified through the hash API: %v", stored)
	}
	Del(key)
}

func TestHashIsNotAPlainValue(t *testing.T) {
	key := "TestHashIsNotAPlainValue"
	HSet(key, "f1", 1, 0, nil)
	if value, found := Get(key); found {
		t.Errorf("Get read a hash as a plain value: %v", value)
	}
	Del(key)
}

// ----------------------------------------------------------- timer ids ----

// Timer ids used to be key + ":::" + field, which two different key/field
// pairs can produce. Cancelling or rescheduling one then hit the other.
func TestTimerIDIsInjective(t *testing.T) {
	pairs := [][2]string{
		{"a:::b", ""},
		{"a", "b:::"},
		{"a:", "::b"},
		{"", "a:::b"},
		{"ab", ""},
		{"a", "b"},
		{"1:a", ""},
	}
	seen := make(map[string][2]string, len(pairs))
	for _, pair := range pairs {
		id := timerID(pair[0], pair[1])
		if other, ok := seen[id]; ok {
			t.Errorf("timerID%v and timerID%v both produce %q", pair, other, id)
			continue
		}
		seen[id] = pair
	}
}

func TestCollidingKeysKeepSeparateTimers(t *testing.T) {
	t.Parallel()
	// Under the old scheme both of these map to the id "a:::b:::", so storing
	// the plain key cancelled the hash field's timer and it never expired.
	hashKey, plainKey := "TestColliding/a", "TestColliding/a:::b"
	HSet(hashKey, "b:::", 1, ttl, nil)
	Set(plainKey, 1, 0, nil)

	time.Sleep(beyondTTL)
	assertFieldAbsent(t, hashKey, "b:::")
	assertValue(t, plainKey, 1)
	Del(hashKey, plainKey)
}

// ----------------------------------------------------------- callbacks ----

// A panicking callback used to take the process down with it.
func TestCallbackPanicIsContained(t *testing.T) {
	t.Parallel()
	key := "TestCallbackPanicIsContained"
	entered := make(chan struct{})
	Set(key, 1, ttl, func(string, interface{}) {
		close(entered)
		panic("callback panic, expected by TestCallbackPanicIsContained")
	})

	select {
	case <-entered:
	case <-time.After(beyondTTL + time.Second):
		t.Fatal("expiration callback never fired")
	}
	time.Sleep(settleTime)

	// The cache has to keep working after the panic.
	Set(key, 2, 0, nil)
	assertValue(t, key, 2)
	Del(key)
}

// A callback runs with the lock released, so it may call back into the cache.
func TestCallbackMayUseTheCache(t *testing.T) {
	t.Parallel()
	key := "TestCallbackMayUseTheCache"
	done := make(chan bool, 1)
	Set(key, 1, ttl, func(k string, value interface{}) {
		Set(k+"/renewed", value, 0, nil)
		_, found := Get(k)
		done <- found
	})

	select {
	case found := <-done:
		if found {
			t.Error("the item was still readable from its own expiration callback")
		}
	case <-time.After(beyondTTL + time.Second):
		t.Fatal("expiration callback never fired")
	}
	assertValue(t, key+"/renewed", 1)
	Del(key + "/renewed")
}

// --------------------------------------------------------- concurrency ----

// Mixed concurrent use, meaningful under -race. It also iterates the maps
// HGetAll returns while the janitor expires fields, which used to be a fatal
// concurrent map access.
func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	const workers = 8
	deadline := time.Now().Add(3 * time.Second)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			rnd := rand.New(rand.NewSource(int64(w)))
			for time.Now().Before(deadline) {
				key := fmt.Sprintf("TestConcurrentUse/%d", rnd.Intn(16))
				field := fmt.Sprintf("f%d", rnd.Intn(8))
				switch rnd.Intn(10) {
				case 0:
					Set(key, w, time.Duration(rnd.Intn(2))*time.Second, func(string, interface{}) {})
				case 1:
					Get(key)
				case 2:
					Expire(key, time.Duration(rnd.Intn(2))*time.Second)
				case 3:
					Del(key)
				case 4:
					HSet(key, field, w, time.Duration(rnd.Intn(2))*time.Second, func(string, string, interface{}) {})
				case 5:
					HMSet(key, field, w)
				case 6:
					HGet(key, field)
				case 7:
					HDel(key, field)
				case 8:
					HExpire(key, field, time.Duration(rnd.Intn(2))*time.Second)
				case 9:
					if fields, found := HGetAll(key); found {
						for f := range fields {
							_ = fields[f]
						}
					}
				}
			}
		}(w)
	}
	wg.Wait()

	keys := make([]string, 0, 16)
	for i := 0; i < 16; i++ {
		keys = append(keys, fmt.Sprintf("TestConcurrentUse/%d", i))
	}
	Del(keys...)
}

// ------------------------------------------------------------- internals ----

// assertNoLeakedState checks that removing a key left nothing behind in the
// bookkeeping maps, which is where the old cleanup paths drifted apart.
func assertNoLeakedState(t *testing.T, key string) {
	t.Helper()
	c.mu.RLock()
	defer c.mu.RUnlock()

	if _, ok := c.items[key]; ok {
		t.Errorf("items still holds %q", key)
	}
	if _, ok := c.itemFunc[key]; ok {
		t.Errorf("itemFunc still holds %q", key)
	}
	if fields, ok := c.itemFieldFunc[key]; ok {
		t.Errorf("itemFieldFunc still holds %q: %d callbacks", key, len(fields))
	}
	// Timer ids are len(key) + ":" + key + field, so every id belonging to key
	// starts with its prefix, and no id of another key does.
	prefix := timerID(key, "")
	for id := range c.timerSeq {
		if strings.HasPrefix(id, prefix) {
			t.Errorf("timerSeq still holds timer %q of key %q", id, key)
		}
	}
}

func TestWheelDurationNeverRoundsDown(t *testing.T) {
	tests := []struct {
		expiration time.Duration
		want       time.Duration
	}{
		{time.Nanosecond, 2 * time.Second},
		{10 * time.Millisecond, 2 * time.Second},
		{time.Second, 2 * time.Second},
		{1500 * time.Millisecond, 3 * time.Second},
		{2 * time.Second, 3 * time.Second},
		{time.Minute, 61 * time.Second},
	}
	for _, tt := range tests {
		if got := wheelDuration(tt.expiration); got != tt.want {
			t.Errorf("wheelDuration(%v) = %v, want %v", tt.expiration, got, tt.want)
		}
		if got := wheelDuration(tt.expiration); got < tt.expiration {
			t.Errorf("wheelDuration(%v) = %v, which expires early", tt.expiration, got)
		}
	}
	// A time to live large enough to overflow the rounding must stay positive,
	// or the wheel would file it in a slot it never reaches.
	if got := wheelDuration(time.Duration(1 << 62)); got <= 0 {
		t.Errorf("wheelDuration of a huge expiration = %v, want a positive duration", got)
	}
}

// A timer runs in a goroutine of its own, so the entry it was created for may
// already have been replaced by the time the janitor takes the lock. The
// janitor has to recognise such a timer and leave the new entry alone.
func TestJanitorIgnoresStaleTimers(t *testing.T) {
	key := "TestJanitorIgnoresStaleTimers"

	Set(key, 1, time.Hour, nil)
	seq := timerGeneration(t, key, "")
	runJanitor(timerData{key: key, seq: seq - 1})
	assertValue(t, key, 1)
	runJanitor(timerData{key: key, seq: seq})
	assertAbsent(t, key)

	HSet(key, "f1", 1, time.Hour, nil)
	HSet(key, "f2", 2, time.Hour, nil)
	seq = timerGeneration(t, key, "f1")
	runJanitor(timerData{key: key, field: "f1", seq: seq - 1})
	assertField(t, key, "f1", 1)
	runJanitor(timerData{key: key, field: "f1", seq: seq})
	assertFieldAbsent(t, key, "f1")
	assertField(t, key, "f2", 2)

	// A timer for an entry that is simply gone, one for a field of a plain
	// value, and a payload the janitor does not recognise are all no-ops.
	Set(key+"/plain", "v", 0, nil)
	runJanitor(timerData{key: key + "/missing", seq: 1})
	runJanitor(timerData{key: key, field: "missing", seq: 1})
	runJanitor(timerData{key: key + "/plain", field: "f1", seq: 1})
	runJanitor("not a timerData")
	assertField(t, key, "f2", 2)
	assertValue(t, key+"/plain", "v")

	Del(key, key+"/plain")
}

func timerGeneration(t *testing.T, key, field string) uint64 {
	t.Helper()
	c.mu.RLock()
	defer c.mu.RUnlock()
	seq, ok := c.timerSeq[timerID(key, field)]
	if !ok {
		t.Fatalf("no timer registered for (%q, %q)", key, field)
	}
	return seq
}

// The value handed to an item's expiration callback must not alias the hash
// the cache keeps.
func TestItemSnapshotCopiesHash(t *testing.T) {
	fields := map[string]interface{}{"f1": 1}
	it := &item{kind: kindHash, fields: fields}

	got, ok := it.snapshot().(map[string]interface{})
	if !ok {
		t.Fatalf("snapshot of a hash = %T, want map[string]interface{}", it.snapshot())
	}
	if got["f1"] != 1 {
		t.Errorf("snapshot = %v, want f1 = 1", got)
	}
	got["f2"] = 2
	if len(fields) != 1 {
		t.Errorf("snapshot aliased the item's own fields: %v", fields)
	}
}

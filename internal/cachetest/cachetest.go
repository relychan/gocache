// Package cachetest verifies that remote stores follow the behavior of the gocache.Cache interface.
package cachetest

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/relychan/gocache"
	"github.com/relychan/goutils"
)

// TTL is the time-to-live of caches with expiry that are created by the suite.
const TTL = 2 * time.Second

// User is a struct value that is encoded in JSON.
type User struct {
	Name string `json:"name"`
}

// Suite describes how to create stores that are connected to the same server.
type Suite struct {
	NewString func(t *testing.T, keyPrefix string, ttl goutils.Duration) gocache.Cache[string]
	NewBytes  func(t *testing.T, keyPrefix string) gocache.Cache[[]byte]
	NewUser   func(t *testing.T, keyPrefix string) gocache.Cache[User]
	// Advance moves the clock of the server forward.
	Advance func(d time.Duration)
}

// Run the suite.
func (s Suite) Run(t *testing.T) {
	t.Helper()

	t.Run("operations", s.testOperations)
	t.Run("codecs", s.testCodecs)
	t.Run("clear", s.testClear)
	t.Run("delete prefix", s.testDeletePrefix)
	t.Run("ttl", s.testTTL)
	t.Run("ttl option", s.testTTLOption)
	t.Run("concurrent", s.testConcurrent)
	t.Run("canceled", s.testCanceled)
	t.Run("close", s.testClose)
}

func (s Suite) testOperations(t *testing.T) {
	ctx := context.Background()
	cache := s.NewString(t, "operations", 0)

	assertMiss(t, cache, "a")
	assertResult(t, "Set new key", true)(cache.Set(ctx, "a", "1"))
	assertHit(t, cache, "a", "1")
	assertResult(t, "Set existing key", false)(cache.Set(ctx, "a", "2"))
	assertHit(t, cache, "a", "2")
	assertResult(t, "Delete existing key", true)(cache.Delete(ctx, "a"))
	assertMiss(t, cache, "a")
	assertResult(t, "Delete absent key", false)(cache.Delete(ctx, "a"))

	// An empty value is a hit, and replacing it is not an insertion.
	assertResult(t, "Set empty value", true)(cache.Set(ctx, "a", ""))
	assertHit(t, cache, "a", "")
	assertResult(t, "Replace empty value", false)(cache.Set(ctx, "a", "3"))
}

func (s Suite) testCodecs(t *testing.T) {
	ctx := context.Background()

	raw := "\x00\xff\r\n"
	byteCache := s.NewBytes(t, "codecs-bytes")
	assertResult(t, "Set bytes", true)(byteCache.Set(ctx, "a", []byte(raw)))

	data, err := byteCache.Get(ctx, "a")
	if err != nil || string(data) != raw {
		t.Fatalf("Get bytes: got (%q, %v)", data, err)
	}

	// Bytes must be stored as they are, so they are readable by a string cache.
	assertHit(t, s.NewString(t, "codecs-bytes", 0), "a", raw)

	userCache := s.NewUser(t, "codecs-user")
	assertResult(t, "Set user", true)(userCache.Set(ctx, "a", User{Name: "x"}))

	user, err := userCache.Get(ctx, "a")
	if err != nil || user.Name != "x" {
		t.Fatalf("Get user: got (%v, %v)", user, err)
	}

	assertResult(t, "Set malformed", false)(s.NewString(t, "codecs-user", 0).Set(ctx, "a", "{"))

	_, err = userCache.Get(ctx, "a")
	if err == nil || errors.Is(err, gocache.ErrCacheMiss) {
		t.Fatalf("Get malformed: got %v, want a decoding error", err)
	}
}

func (s Suite) testClear(t *testing.T) {
	ctx := context.Background()

	// The special characters must not be treated as a pattern.
	cache := s.NewString(t, `clear[ab]*`, 0)
	others := []gocache.Cache[string]{
		s.NewString(t, "cleara1", 0),
		s.NewString(t, `clear[ab]*2`, 0),
	}

	for _, other := range others {
		assertResult(t, "Set other", true)(other.Set(ctx, "a", "1"))
	}

	// More than the page size of SCAN.
	const total = 2500

	var wg sync.WaitGroup

	for worker := range 10 {
		wg.Go(func() {
			for i := worker; i < total; i += 10 {
				_, err := cache.Set(ctx, strconv.Itoa(i), "1")
				if err != nil {
					t.Error(err)
				}
			}
		})
	}

	wg.Wait()

	err := cache.Clear(ctx)
	if err != nil {
		t.Fatalf("Clear(): %s", err)
	}

	for i := range total {
		assertMiss(t, cache, strconv.Itoa(i))
	}

	for _, other := range others {
		assertHit(t, other, "a", "1")
	}

	err = cache.Clear(ctx)
	if err != nil {
		t.Fatalf("Clear() without keys: %s", err)
	}
}

func (s Suite) testTTL(t *testing.T) {
	ctx := context.Background()
	cache := s.NewString(t, "ttl", goutils.Duration(TTL))
	persistent := s.NewString(t, "persistent", 0)

	_, _ = cache.Set(ctx, "rewritten", "1")
	_, _ = cache.Set(ctx, "read", "1")
	_, _ = persistent.Set(ctx, "a", "1")

	s.Advance(TTL * 6 / 10)

	_, _ = cache.Set(ctx, "rewritten", "2")
	assertHit(t, cache, "read", "1")

	// Reading does not renew the TTL.
	s.Advance(TTL * 6 / 10)
	assertHit(t, cache, "rewritten", "2")
	assertMiss(t, cache, "read")

	s.Advance(TTL * 6 / 10)
	assertMiss(t, cache, "rewritten")
	assertHit(t, persistent, "a", "1")

	// The key expired, so it is new again.
	assertResult(t, "Set expired key", true)(cache.Set(ctx, "rewritten", "3"))
}

func (s Suite) testTTLOption(t *testing.T) {
	ctx := context.Background()
	cache := s.NewString(t, "ttl-option", goutils.Duration(TTL))
	persistent := s.NewString(t, "persistent-option", 0)

	_, _ = cache.Set(ctx, "long", "1", gocache.WithTTL(10*TTL))
	_, _ = cache.Set(ctx, "forever", "1", gocache.WithTTL(0))
	_, _ = persistent.Set(ctx, "a", "1", gocache.WithTTL(TTL))
	// Shorter than the precision of the server.
	assertResult(
		t,
		"Set tiny TTL",
		true,
	)(
		cache.Set(ctx, "tiny", "1", gocache.WithTTL(time.Microsecond)),
	)

	assertHit(t, persistent, "a", "1")

	s.Advance(TTL * 12 / 10)
	assertMiss(t, cache, "tiny")
	assertMiss(t, persistent, "a")
	assertHit(t, cache, "long", "1")
	assertHit(t, cache, "forever", "1")
}

func (s Suite) testDeletePrefix(t *testing.T) {
	ctx := context.Background()
	cache := s.NewString(t, "delete-prefix", 0)
	other := s.NewString(t, "delete-prefix2", 0)

	// The special characters must not be treated as a pattern.
	for _, key := range []string{"a*:1", "a*:2", "a*", "ab:1", "b:a*:1"} {
		assertResult(t, "Set", true)(cache.Set(ctx, key, "1"))
	}

	assertResult(t, "Set other", true)(other.Set(ctx, "a*:1", "1"))

	assertResult(t, "Delete prefix", true)(cache.Delete(ctx, "a*:", gocache.WithPrefix()))
	assertResult(t, "Delete absent prefix", false)(cache.Delete(ctx, "a*:", gocache.WithPrefix()))

	assertMiss(t, cache, "a*:1")
	assertMiss(t, cache, "a*:2")

	for _, key := range []string{"a*", "ab:1", "b:a*:1"} {
		assertHit(t, cache, key, "1")
	}

	assertHit(t, other, "a*:1", "1")
}

func (s Suite) testConcurrent(t *testing.T) {
	ctx := context.Background()
	cache := s.NewString(t, "concurrent", 0)

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		inserted int
	)

	for range 20 {
		wg.Go(func() {
			ok, err := cache.Set(ctx, "a", "1")
			if err != nil {
				t.Error(err)
			}

			if ok {
				mu.Lock()
				inserted++
				mu.Unlock()
			}
		})
	}

	wg.Wait()

	if inserted != 1 {
		t.Errorf("inserted: got %d, want exactly 1", inserted)
	}
}

func (s Suite) testCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cache := s.NewString(t, "canceled", 0)

	cancel()

	_, err := cache.Get(ctx, "a")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Get(): got %v, want context.Canceled", err)
	}
}

func (s Suite) testClose(t *testing.T) {
	ctx := context.Background()
	cache := s.NewString(t, "close", 0)

	assertResult(t, "Set", true)(cache.Set(ctx, "a", "1"))
	cache.Close(ctx)
	cache.Close(ctx)

	// Values outlive the client.
	assertHit(t, s.NewString(t, "close", 0), "a", "1")
}

func assertHit(t *testing.T, cache gocache.Cache[string], key string, want string) {
	t.Helper()

	got, err := cache.Get(context.Background(), key)
	if err != nil || got != want {
		t.Fatalf("Get(%q): got (%q, %v), want (%q, nil)", key, got, err, want)
	}
}

func assertMiss(t *testing.T, cache gocache.Cache[string], key string) {
	t.Helper()

	got, err := cache.Get(context.Background(), key)
	if got != "" || !errors.Is(err, gocache.ErrCacheMiss) {
		t.Fatalf("Get(%q): got (%q, %v), want ErrCacheMiss", key, got, err)
	}
}

// outcome is the boolean result of Set and Delete.
type outcome bool

func assertResult(t *testing.T, name string, want outcome) func(bool, error) {
	t.Helper()

	return func(got bool, err error) {
		t.Helper()

		if err != nil || outcome(got) != want {
			t.Fatalf("%s: got (%t, %v), want (%t, nil)", name, got, err, want)
		}
	}
}

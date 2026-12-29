package memory

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/relychan/goutils"
	"github.com/relychan/rely-cache/gocache"
)

func newTestCache(t *testing.T, conf gocache.CacheOptions) gocache.Cache[string] {
	t.Helper()

	cache, err := NewMemoryCache[string](conf, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("failed to create cache: %s", err)
	}

	return cache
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

func assertResult(t *testing.T, name string, got bool, err error, want bool) {
	t.Helper()

	if err != nil || got != want {
		t.Fatalf("%s: got (%t, %v), want (%t, nil)", name, got, err, want)
	}
}

func TestMemoryCache_Operations(t *testing.T) {
	ctx := context.Background()
	cache := newTestCache(t, gocache.CacheOptions{})
	defer cache.Close(ctx)

	if cache.Type() != CacheTypeMemory {
		t.Errorf("Type(): got %q, want %q", cache.Type(), CacheTypeMemory)
	}

	assertMiss(t, cache, "a")

	ok, err := cache.Set(ctx, "a", "1")
	assertResult(t, "Set new key", ok, err, true)
	assertHit(t, cache, "a", "1")

	ok, err = cache.Set(ctx, "a", "2")
	assertResult(t, "Set existing key", ok, err, false)
	assertHit(t, cache, "a", "2")

	ok, err = cache.Delete(ctx, "a")
	assertResult(t, "Delete existing key", ok, err, true)
	assertMiss(t, cache, "a")

	ok, err = cache.Delete(ctx, "a")
	assertResult(t, "Delete absent key", ok, err, false)

	_, _ = cache.Set(ctx, "b", "1")
	_, _ = cache.Set(ctx, "c", "1")

	if err := cache.Clear(ctx); err != nil {
		t.Fatalf("Clear(): %s", err)
	}

	assertMiss(t, cache, "b")
	assertMiss(t, cache, "c")
}

func TestMemoryCache_SetRenewsTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		cache := newTestCache(t, gocache.CacheOptions{TTL: goutils.Duration(10 * time.Second)})
		defer cache.Close(ctx)

		_, _ = cache.Set(ctx, "rewritten", "1")
		_, _ = cache.Set(ctx, "read", "1")

		time.Sleep(7 * time.Second)

		_, _ = cache.Set(ctx, "rewritten", "2")
		assertHit(t, cache, "read", "1")

		// 14s after creation: only the rewritten key is alive. Reading does not renew the TTL.
		time.Sleep(7 * time.Second)
		assertHit(t, cache, "rewritten", "2")
		assertMiss(t, cache, "read")

		time.Sleep(7 * time.Second)
		assertMiss(t, cache, "rewritten")
	})
}

func TestMemoryCache_NoTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		cache := newTestCache(t, gocache.CacheOptions{})
		defer cache.Close(ctx)

		_, _ = cache.Set(ctx, "a", "1")

		time.Sleep(1000 * time.Hour)
		assertHit(t, cache, "a", "1")
	})
}

func TestMemoryCache_Capacity(t *testing.T) {
	ctx := context.Background()
	cache := newTestCache(t, gocache.CacheOptions{Capacity: 5})
	defer cache.Close(ctx)

	for i := range 100 {
		_, _ = cache.Set(ctx, strconv.Itoa(i), "v")
	}

	store := cache.(*MemoryCache[string]).cache
	store.CleanUp()

	if size := store.EstimatedSize(); size > 5 {
		t.Errorf("size: got %d, want at most 5", size)
	}
}

// synctest fails with a deadlock if the cleanup goroutine is still running when the test returns.
func TestMemoryCache_Close(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		cache := newTestCache(t, gocache.CacheOptions{TTL: goutils.Duration(time.Minute)})

		_, _ = cache.Set(ctx, "a", "1")

		cache.Close(ctx)
		cache.Close(ctx)
		assertMiss(t, cache, "a")
	})
}

func TestNewMemoryCache_NilLogger(t *testing.T) {
	cache, err := NewMemoryCache[string](gocache.CacheOptions{}, nil)
	if err != nil {
		t.Fatalf("failed to create cache: %s", err)
	}

	cache.Close(context.Background())
}

func TestMemoryCache_Concurrent(t *testing.T) {
	ctx := context.Background()
	cache := newTestCache(t, gocache.CacheOptions{Capacity: 10, TTL: goutils.Duration(time.Minute)})
	defer cache.Close(ctx)

	var wg sync.WaitGroup

	for range 8 {
		wg.Go(func() {
			for i := range 500 {
				key := strconv.Itoa(i % 20)
				_, _ = cache.Set(ctx, key, key)

				if value, err := cache.Get(ctx, key); err == nil && value != key {
					t.Errorf("Get(%q): got %q", key, value)
				}

				_, _ = cache.Delete(ctx, key)
			}
		})
	}

	wg.Wait()
}

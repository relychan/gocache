package cachemanager

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/relychan/gocache"
	"github.com/relychan/goutils"
)

var errDown = errors.New("store is down")

// fakeStore is a map that can fail or hang.
type fakeStore struct {
	mu      sync.Mutex
	name    gocache.CacheType
	values  map[string]string
	err     error // returned by all operations
	pingErr error // returned by health checks
	hang    bool
	calls   int
	clears  int
	closed  int
	ttl     time.Duration // of the last Set call
}

func newFake(name gocache.CacheType) *fakeStore {
	return &fakeStore{name: name, values: map[string]string{}}
}

func (f *fakeStore) setDown(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err, f.pingErr = err, err
}

func (f *fakeStore) begin(ctx context.Context) error {
	f.mu.Lock()
	hang := f.hang
	f.calls++
	f.mu.Unlock()

	if hang {
		<-ctx.Done()

		return ctx.Err()
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	return f.err
}

func (f *fakeStore) Type() gocache.CacheType { return f.name }

func (f *fakeStore) Get(ctx context.Context, key string) (string, error) {
	if err := f.begin(ctx); err != nil {
		return "", err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if value, ok := f.values[key]; ok {
		return value, nil
	}

	return "", gocache.ErrCacheMiss
}

func (f *fakeStore) Set(
	ctx context.Context,
	key string,
	value string,
	opts ...gocache.SetOption,
) (bool, error) {
	if err := f.begin(ctx); err != nil {
		return false, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	_, ok := f.values[key]
	f.values[key] = value
	f.ttl = gocache.NewSetOptions(0, opts...).TTL

	return !ok, nil
}

func (f *fakeStore) Delete(
	ctx context.Context,
	key string,
	opts ...gocache.DeleteOption,
) (bool, error) {
	if err := f.begin(ctx); err != nil {
		return false, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if gocache.NewDeleteOptions(opts...).Prefix {
		before := len(f.values)
		maps.DeleteFunc(f.values, func(k, _ string) bool { return strings.HasPrefix(k, key) })

		return len(f.values) < before, nil
	}

	_, ok := f.values[key]
	delete(f.values, key)

	return ok, nil
}

func (f *fakeStore) Clear(ctx context.Context) error {
	if err := f.begin(ctx); err != nil {
		return err
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.values)
	f.clears++

	return nil
}

func (f *fakeStore) Close(context.Context) { f.closed++ }

func (f *fakeStore) HealthCheck(ctx context.Context) error {
	f.mu.Lock()
	hang, err := f.hang, f.pingErr
	f.mu.Unlock()

	if hang {
		<-ctx.Done()

		return ctx.Err()
	}

	return err
}

func (f *fakeStore) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls
}

func (f *fakeStore) has(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.values[key]

	return ok
}

type fixture struct {
	*CacheManager[string]
	primary, backup *fakeStore
}

// run the test with two stores, a health check every 5s, 3 failures to be unhealthy and 2 checks to be healthy.
func run(t *testing.T, test func(t *testing.T, f fixture)) {
	t.Helper()

	synctest.Test(t, func(t *testing.T) {
		primary, backup := newFake("primary"), newFake("backup")

		cache, err := NewCacheManager(
			[]gocache.Cache[string]{primary, backup},
			CacheHealthCheckConfig{},
			slog.New(slog.DiscardHandler),
		)
		if err != nil {
			t.Fatal(err)
		}
		defer cache.Close(context.Background())

		synctest.Wait()
		test(t, fixture{cache.(*CacheManager[string]), primary, backup})
	})
}

func (f fixture) set(t *testing.T, key, value string) {
	t.Helper()

	if _, err := f.Set(t.Context(), key, value); err != nil {
		t.Fatalf("Set(%q): %s", key, err)
	}
}

func (f fixture) want(t *testing.T, key, want string) {
	t.Helper()

	got, err := f.Get(t.Context(), key)
	if want == "" && errors.Is(err, gocache.ErrCacheMiss) {
		return
	}

	if err != nil || got != want {
		t.Fatalf("Get(%q): got (%q, %v), want %q", key, got, err, want)
	}
}

func (f fixture) wantActive(t *testing.T, want gocache.CacheType) {
	t.Helper()

	var got gocache.CacheType
	for _, status := range f.Status() {
		if status.Active {
			got = status.Type
		}
	}

	if want != f.Type() {
		t.Fatalf("Type(): got %q, want %q", f.Type(), want)
	}

	if got != want {
		t.Fatalf("active store: got %q, want %q", got, want)
	}
}

func pass(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func TestCacheManager_UsesPreferredStore(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.set(t, "a", "1")
		f.want(t, "a", "1")
		f.want(t, "missing", "") // a miss does not reach the next store
		f.wantActive(t, "primary")

		if calls := f.backup.callCount(); calls != 0 {
			t.Errorf("backup calls: got %d, want 0", calls)
		}
	})
}

func TestCacheManager_FailoverAndRecovery(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.set(t, "kept", "1")
		f.set(t, "updated", "1")
		f.set(t, "deleted", "1")

		f.primary.setDown(errDown)

		// Every call is served by the backup, even before the primary becomes unhealthy.
		f.set(t, "updated", "2")
		f.want(t, "updated", "2")

		if _, err := f.Delete(t.Context(), "deleted"); err != nil {
			t.Fatal(err)
		}

		f.want(t, "kept", "") // the third failure
		f.wantActive(t, "backup")

		// The unhealthy store is not called anymore.
		before := f.primary.callCount()
		f.set(t, "new", "1")
		f.want(t, "new", "1")

		if calls := f.primary.callCount(); calls != before {
			t.Errorf("primary is called %d times while it is unhealthy", calls-before)
		}

		f.primary.setDown(nil)
		pass(5 * time.Second)
		f.wantActive(t, "backup") // one successful check is not enough
		pass(5 * time.Second)
		f.wantActive(t, "primary")

		// Values that were not changed are kept. Stale values are removed.
		f.want(t, "kept", "1")
		f.want(t, "updated", "")
		f.want(t, "deleted", "")

		// The backup is cleared, so its values do not come back in the next failover.
		f.set(t, "new", "2")
		pass(5 * time.Second)

		if f.backup.has("new") || f.backup.has("updated") {
			t.Error("backup must be cleared after the recovery")
		}

		clears := f.backup.clears
		pass(time.Minute)

		if f.backup.clears != clears {
			t.Error("unused backup must not be cleared again")
		}
	})
}

// A single failure does not make the store unhealthy, but the key must not be stale.
func TestCacheManager_TransientFailure(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.set(t, "a", "1")
		f.set(t, "b", "1")

		f.primary.setDown(errDown)
		f.set(t, "a", "2")
		f.primary.setDown(nil)

		f.wantActive(t, "primary")
		f.want(t, "a", "2")
		f.want(t, "b", "1")

		// The next write reaches the primary, and the old value in the backup is removed.
		f.set(t, "a", "3")
		f.want(t, "a", "3")

		if !f.primary.has("a") || f.backup.has("a") {
			t.Error("the value must be in the primary only")
		}
	})
}

func TestCacheManager_HealthCheckDetectsOutage(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.primary.setDown(errDown)
		pass(5 * time.Second)
		f.wantActive(t, "backup")

		if calls := f.primary.callCount(); calls != 0 {
			t.Errorf("primary calls: got %d, want 0", calls)
		}
	})
}

// The deadline of the caller is not a failure of the store, but it triggers a health check.
func TestCacheManager_CallerDeadline(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		pass(1500 * time.Millisecond)

		f.primary.mu.Lock()
		f.primary.hang = true
		f.primary.mu.Unlock()

		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()

		if _, err := f.Get(ctx, "a"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v, want DeadlineExceeded", err)
		}

		f.wantActive(t, "primary")
		pass(time.Second)
		f.wantActive(t, "backup")

		f.primary.mu.Lock()
		f.primary.hang = false
		f.primary.mu.Unlock()
		pass(10 * time.Second)
		f.wantActive(t, "primary")
	})
}

func TestCacheManager_InvalidValue(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.primary.mu.Lock()
		f.primary.err = fmt.Errorf("wrapped: %w", gocache.ErrInvalidValue)
		f.primary.mu.Unlock()

		for range 10 {
			if _, err := f.Get(t.Context(), "a"); !errors.Is(err, gocache.ErrInvalidValue) {
				t.Fatalf("got %v, want ErrInvalidValue", err)
			}
		}

		f.wantActive(t, "primary")
	})
}

func TestCacheManager_AllDown(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.primary.setDown(errDown)
		f.backup.setDown(errDown)

		_, err := f.Get(t.Context(), "a")
		if !errors.Is(err, ErrNoAvailableStore) || !errors.Is(err, errDown) ||
			errors.Is(err, gocache.ErrCacheMiss) {
			t.Errorf("Get(): got %v", err)
		}

		pass(5 * time.Second)

		if err := f.HealthCheck(t.Context()); !errors.Is(err, ErrNoAvailableStore) {
			t.Errorf("HealthCheck(): got %v", err)
		}

		if err := f.Clear(t.Context()); !errors.Is(err, ErrNoAvailableStore) {
			t.Errorf("Clear(): got %v", err)
		}

		f.primary.setDown(nil)
		f.backup.setDown(nil)
		pass(10 * time.Second)
		f.wantActive(t, "primary")
	})
}

func TestCacheManager_ClearDuringOutage(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.set(t, "a", "1")
		f.primary.setDown(errDown)
		pass(5 * time.Second)

		if err := f.Clear(t.Context()); err != nil {
			t.Fatal(err)
		}

		f.primary.setDown(nil)
		pass(10 * time.Second)
		f.wantActive(t, "primary")
		f.want(t, "a", "")
	})
}

// The store is cleared if there are too many keys to remember.
func TestCacheManager_JournalOverflow(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.set(t, "kept", "1")
		f.primary.setDown(errDown)
		pass(5 * time.Second)

		for i := range maxJournalKeys + 1 {
			f.set(t, strconv.Itoa(i), "2")
		}

		if keys := len(f.stores[0].journal.keys); keys > maxJournalKeys {
			t.Errorf("journal keys: got %d", keys)
		}

		f.primary.setDown(nil)
		pass(10 * time.Second)
		f.wantActive(t, "primary")
		f.want(t, "kept", "")
	})
}

func TestCacheManager_Close(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.Close(t.Context())
		f.Close(t.Context())

		if f.primary.closed == 0 || f.backup.closed == 0 {
			t.Error("all stores must be closed")
		}
	})
}

func TestCacheManager_Concurrent(t *testing.T) {
	conf := CacheHealthCheckConfig{Interval: goutils.Duration(time.Millisecond), SuccessThreshold: 1}
	primary, backup := newFake("primary"), newFake("backup")

	cache, err := NewCacheManager(
		[]gocache.Cache[string]{primary, backup},
		conf,
		slog.New(slog.DiscardHandler),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close(t.Context())

	var wg sync.WaitGroup

	for range 8 {
		wg.Go(func() {
			for i := range 2000 {
				key := strconv.Itoa(i % 20)
				if _, err := cache.Set(t.Context(), key, key); err != nil {
					t.Error(err)
				}

				if value, err := cache.Get(t.Context(), key); err == nil && value != key {
					t.Errorf("Get(%q): got %q", key, value)
				}

				_, _ = cache.Delete(t.Context(), key)
			}
		})
	}

	for i := range 40 {
		if i%2 == 0 {
			primary.setDown(errDown)
		} else {
			primary.setDown(nil)
		}

		time.Sleep(2 * time.Millisecond)
	}

	wg.Wait()
}

func TestNewCacheManager_NoStore(t *testing.T) {
	if _, err := NewCacheManager[string](
		nil,
		CacheHealthCheckConfig{},
		nil,
	); !errors.Is(
		err,
		ErrStoreRequired,
	) {
		t.Errorf("got %v, want ErrStoreRequired", err)
	}
}

func TestCacheManager_SetTTL(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.primary.setDown(errDown)

		if _, err := f.Set(t.Context(), "a", "1", gocache.WithTTL(time.Minute)); err != nil {
			t.Fatal(err)
		}

		if f.backup.ttl != time.Minute {
			t.Errorf("ttl: got %s, want 1m", f.backup.ttl)
		}
	})
}

func (f fixture) deletePrefix(t *testing.T, prefix string, want bool) {
	t.Helper()

	got, err := f.Delete(t.Context(), prefix, gocache.WithPrefix())
	if err != nil || got != want {
		t.Fatalf("Delete(%q): got (%t, %v), want (%t, nil)", prefix, got, err, want)
	}
}

func TestCacheManager_DeletePrefix(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.set(t, "a:1", "1")
		f.set(t, "b:1", "1")

		// Left by a recent failover.
		f.backup.values["a:2"] = "1"

		f.deletePrefix(t, "a:", true)
		f.deletePrefix(t, "a:", false)
		f.want(t, "a:1", "")
		f.want(t, "b:1", "1")

		if f.backup.has("a:2") {
			t.Error("the prefix must be deleted from fallback stores")
		}
	})
}

// The manager does not know which keys the store missed, so the store is cleared before it is used again.
func TestCacheManager_DeletePrefixDuringOutage(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.set(t, "a:1", "1")

		f.primary.setDown(errDown)
		f.deletePrefix(t, "a:", false)
		f.wantActive(t, "backup")

		f.primary.setDown(nil)
		pass(20 * time.Second)
		f.wantActive(t, "primary")
		f.want(t, "a:1", "")
	})
}

func TestCacheManager_DeletePrefixWithoutStore(t *testing.T) {
	run(t, func(t *testing.T, f fixture) {
		f.primary.setDown(errDown)
		f.backup.setDown(errDown)

		if _, err := f.Delete(t.Context(), "a:", gocache.WithPrefix()); !errors.Is(err, ErrNoAvailableStore) {
			t.Errorf("got %v, want ErrNoAvailableStore", err)
		}
	})
}

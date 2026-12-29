package remotecache

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var errProvider = errors.New("provider error")

type fakeProvider struct {
	calls    atomic.Int64
	fail     atomic.Bool
	lifetime time.Duration
	latency  time.Duration
}

func (fp *fakeProvider) GetCredentials(ctx context.Context) (Credentials, error) {
	count := fp.calls.Add(1)

	select {
	case <-time.After(fp.latency):
	case <-ctx.Done():
		return Credentials{}, ctx.Err()
	}

	if fp.fail.Load() {
		return Credentials{}, errProvider
	}

	result := Credentials{Password: strconv.FormatInt(count, 10)}
	if fp.lifetime > 0 {
		result.ExpiresAt = time.Now().Add(fp.lifetime)
	}

	return result, nil
}

func assertPassword(t *testing.T, cache *CredentialsCache, want string) time.Time {
	t.Helper()

	got, refreshAt, err := cache.Get(context.Background())
	if err != nil || got.Password != want {
		t.Fatalf("got (%q, %v), want %q", got.Password, err, want)
	}

	return refreshAt
}

func TestCredentialsCache_Renew(t *testing.T) {
	for lifetime, wantMargin := range map[time.Duration]time.Duration{
		15 * time.Minute: 225 * time.Second,
		time.Hour:        maxRefreshMargin,
		24 * time.Hour:   maxRefreshMargin,
	} {
		synctest.Test(t, func(t *testing.T) {
			provider := &fakeProvider{lifetime: lifetime}
			cache := NewCredentialsCache(provider)

			refreshAt := assertPassword(t, cache, "1")
			if got := lifetime - time.Until(refreshAt); got != wantMargin {
				t.Errorf("%s: got margin %s, want %s", lifetime, got, wantMargin)
			}

			time.Sleep(time.Until(refreshAt) - time.Second)
			assertPassword(t, cache, "1")
			time.Sleep(time.Second)

			// The current credentials are returned while new ones are being requested.
			next := assertPassword(t, cache, "1")
			if time.Until(next) != minRefreshDelay {
				t.Errorf("got the next refresh in %s", time.Until(next))
			}

			synctest.Wait()
			assertPassword(t, cache, "2")
		})
	}
}

func TestCredentialsCache_ProviderFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		provider := &fakeProvider{lifetime: time.Hour}
		cache := NewCredentialsCache(provider)
		refreshAt := assertPassword(t, cache, "1")

		provider.fail.Store(true)
		time.Sleep(time.Until(refreshAt))

		// Valid credentials are used until they expire, and the provider is not called too often.
		for time.Now().Before(refreshAt.Add(maxRefreshMargin)) {
			time.Sleep(time.Until(assertPassword(t, cache, "1")))
			synctest.Wait()
		}

		if calls := provider.calls.Load(); calls < 10 || calls > 50 {
			t.Errorf("got %d calls", calls)
		}

		if _, _, err := cache.Get(t.Context()); !errors.Is(err, errProvider) {
			t.Errorf("got %v, want the provider error", err)
		}

		provider.fail.Store(false)
		time.Sleep(minRefreshDelay)

		if _, _, err := cache.Get(t.Context()); err != nil {
			t.Error(err)
		}
	})
}

func TestCredentialsCache_SharedAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		provider := &fakeProvider{lifetime: time.Hour, latency: 2 * time.Second}
		cache := NewCredentialsCache(provider)

		// A caller that gives up must not cancel the attempt of others.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		if _, _, err := cache.Get(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v, want a timeout", err)
		}

		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() { assertPassword(t, cache, "1") })
		}

		wg.Wait()
	})
}

func TestCredentialsCache_WithoutExpiry(t *testing.T) {
	cache := NewCredentialsCache(&fakeProvider{})

	for _, want := range []string{"1", "2"} {
		if refreshAt := assertPassword(t, cache, want); !refreshAt.IsZero() {
			t.Errorf("got refresh time %s", refreshAt)
		}
	}
}

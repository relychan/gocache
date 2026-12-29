// Package cachemanager implements a cache that falls back to other stores when the preferred store fails.
package cachemanager

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/relychan/gocache"
)

// minCheckGap limits how often health checks can be requested by operations.
const minCheckGap = time.Second

var (
	// ErrStoreRequired occurs when the manager does not have any store.
	ErrStoreRequired = errors.New("at least one cache store is required")
	// ErrNoAvailableStore occurs when every store is unhealthy or fails.
	ErrNoAvailableStore = errors.New("no cache store is available")
)

// StoreStatus represents the status of a store in the manager.
type StoreStatus struct {
	Type    gocache.CacheType
	Healthy bool
	// Active is true if the store is serving requests.
	Active bool
}

// CacheManager sends operations to the first healthy store, in the order of preference.
//
// If an operation fails, it is retried on the next store. A store is skipped while it is unhealthy,
// and is used again after health checks succeed. Before that, keys that were written during the outage
// are removed from the store, so it does not return stale values.
type CacheManager[T any] struct {
	stores []*store[T]
	logger *slog.Logger
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewCacheManager creates a cache manager. Stores are sorted by preference and owned by the manager,
// which closes them. It logs to [slog.Default] if the logger is nil.
func NewCacheManager[T any](
	stores []gocache.Cache[T],
	conf HealthCheckConfig,
	logger *slog.Logger,
) (gocache.Cache[T], error) {
	if len(stores) == 0 {
		return nil, ErrStoreRequired
	}

	if logger == nil {
		logger = slog.Default()
	}

	// Close calls the cancel function.
	ctx, cancel := context.WithCancel(context.Background()) //nolint:gosec
	result := &CacheManager[T]{
		stores: make([]*store[T], len(stores)),
		logger: logger.With(
			slog.String("type", "cache"),
			slog.String("provider", "manager"),
		),
		cancel: cancel,
	}

	for i, cache := range stores {
		result.stores[i] = newStore(cache, conf)
	}

	for i := range result.stores {
		result.wg.Go(func() { result.watch(ctx, i, conf.GetInterval()) })
	}

	return result, nil
}

var (
	_ gocache.Cache[[]byte] = (*CacheManager[[]byte])(nil)
	_ gocache.HealthChecker = (*CacheManager[[]byte])(nil)
)

// Type returns the type of the active store, or the most preferred store if none is healthy.
// It changes when the manager switches to another store.
func (cm *CacheManager[T]) Type() gocache.CacheType {
	for _, s := range cm.stores {
		if s.isHealthy() {
			return s.cache.Type()
		}
	}

	return cm.stores[0].cache.Type()
}

// Status returns the status of all stores in the order of preference.
func (cm *CacheManager[T]) Status() []StoreStatus {
	result := make([]StoreStatus, len(cm.stores))
	active := false

	for i, s := range cm.stores {
		healthy := s.isHealthy()
		result[i] = StoreStatus{Type: s.cache.Type(), Healthy: healthy, Active: healthy && !active}
		active = active || healthy
	}

	return result
}

// HealthCheck returns an error if there is no healthy store.
func (cm *CacheManager[T]) HealthCheck(_ context.Context) error {
	for _, s := range cm.stores {
		if s.isHealthy() {
			return nil
		}
	}

	return ErrNoAvailableStore
}

// Get the cache value by key from the first available store.
// A miss is a valid result, so the next store is not used.
func (cm *CacheManager[T]) Get(ctx context.Context, key string) (T, error) {
	var empty T

	errs := []error{ErrNoAvailableStore}

	for i, s := range cm.stores {
		if !s.canRead(key) {
			continue
		}

		value, err := s.cache.Get(ctx, key)
		if err == nil || errors.Is(err, gocache.ErrCacheMiss) {
			s.succeed()

			return value, err
		}

		if !cm.shouldFallback(ctx, i, err) {
			return empty, err
		}

		errs = append(errs, err)
	}

	return empty, errors.Join(errs...)
}

// Set adds or replaces the cache value by key in the first available store.
// It returns true if the key was newly added to that store.
func (cm *CacheManager[T]) Set(ctx context.Context, key string, value T) (bool, error) {
	return cm.write(ctx, key, func(cache gocache.Cache[T]) (bool, error) {
		return cache.Set(ctx, key, value)
	})
}

// Delete the cache value by key. It returns true if the key was present in the first available store.
func (cm *CacheManager[T]) Delete(ctx context.Context, key string) (bool, error) {
	return cm.write(ctx, key, func(cache gocache.Cache[T]) (bool, error) {
		return cache.Delete(ctx, key)
	})
}

// Clear all stores. Stores that are not available are cleared before they are used again.
// It returns an error if no store can be cleared immediately.
func (cm *CacheManager[T]) Clear(ctx context.Context) error {
	errs := []error{ErrNoAvailableStore}
	cleared := false

	for i, s := range cm.stores {
		if !s.isHealthy() {
			s.addAllStale()

			continue
		}

		err := s.cache.Clear(ctx)
		if err == nil {
			cleared = true

			continue
		}

		s.addAllStale()
		s.requestCheck()

		if !cm.shouldFallback(ctx, i, err) {
			return err
		}

		errs = append(errs, err)
	}

	if cleared {
		return nil
	}

	return errors.Join(errs...)
}

// Close stops health checks and closes all stores. It is safe to call more than once.
func (cm *CacheManager[T]) Close(ctx context.Context) {
	cm.cancel()
	cm.wg.Wait()

	for _, s := range cm.stores {
		s.cache.Close(ctx)
	}
}

func (cm *CacheManager[T]) write(
	ctx context.Context,
	key string,
	operation func(gocache.Cache[T]) (bool, error),
) (bool, error) {
	errs := []error{ErrNoAvailableStore}

	for i, s := range cm.stores {
		version, ok := s.beginWrite(key, i > 0)
		if !ok {
			continue
		}

		result, err := operation(s.cache)
		if err == nil {
			s.endWrite(key, version)
			cm.invalidateFallbacks(ctx, i, key)

			return result, nil
		}

		if !cm.shouldFallback(ctx, i, err) {
			return false, err
		}

		s.addStaleKey(key)

		errs = append(errs, err)
	}

	return false, errors.Join(errs...)
}

// invalidateFallbacks removes the old value that was written to less preferred stores in a recent failover.
func (cm *CacheManager[T]) invalidateFallbacks(ctx context.Context, active int, key string) {
	for _, s := range cm.stores[active+1:] {
		if !s.isUsed() {
			continue
		}

		_, err := s.cache.Delete(ctx, key)
		if err != nil {
			s.addStaleKey(key)
		}
	}
}

// shouldFallback records the error of the store and checks if the next store should be used.
func (cm *CacheManager[T]) shouldFallback(ctx context.Context, index int, err error) bool {
	if errors.Is(err, gocache.ErrInvalidValue) {
		// The value is wrong, not the store.
		return false
	}

	s := cm.stores[index]

	if ctx.Err() != nil {
		// The caller gave up. It is unknown if the store is slow, so let the health check decide.
		s.requestCheck()

		return false
	}

	if s.fail() {
		cm.logUnhealthy(ctx, index, err)
	}

	return true
}

// watch checks the health of the store until the context is canceled.
func (cm *CacheManager[T]) watch(ctx context.Context, index int, interval time.Duration) {
	s := cm.stores[index]

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		cm.check(ctx, index)

		checkedAt := time.Now()

		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				waiting = false
			case <-s.wake:
				waiting = time.Since(checkedAt) < minCheckGap
			}
		}
	}
}

func (cm *CacheManager[T]) check(ctx context.Context, index int) {
	s := cm.stores[index]

	changed, err := s.check(ctx)
	if changed && err != nil {
		cm.logUnhealthy(ctx, index, err)
	}

	if changed && err == nil {
		cm.logger.InfoContext(ctx, "cache store is healthy again", cm.storeAttrs(index)...)
	}

	if err != nil || !cm.hasCleanStoreBefore(index) {
		return
	}

	err = s.discard(ctx)
	if err != nil && ctx.Err() == nil {
		cm.logger.WarnContext(
			ctx,
			"failed to clear the fallback cache store",
			append(cm.storeAttrs(index), slog.Any("error", err))...,
		)
	}
}

func (cm *CacheManager[T]) hasCleanStoreBefore(index int) bool {
	for _, s := range cm.stores[:index] {
		if s.isClean() {
			return true
		}
	}

	return false
}

func (cm *CacheManager[T]) logUnhealthy(ctx context.Context, index int, err error) {
	cm.logger.WarnContext(
		ctx,
		"cache store is unhealthy",
		append(cm.storeAttrs(index), slog.Any("error", err))...,
	)
}

func (cm *CacheManager[T]) storeAttrs(index int) []any {
	return []any{
		slog.Int("index", index),
		slog.String("store", string(cm.stores[index].cache.Type())),
	}
}

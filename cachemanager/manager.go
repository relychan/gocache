// Package cachemanager implements a cache that falls back to other stores when the preferred store fails.
package cachemanager

import (
	"context"
	"errors"
	"fmt"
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
	stores    []*store[T]
	logger    *slog.Logger
	telemetry *telemetry
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// NewCacheManager creates a cache manager. Stores are sorted by preference and owned by the manager,
// which closes them. It logs to [slog.Default] if the logger is nil.
// If it returns an error, the caller is responsible for closing the stores.
func NewCacheManager[T any](
	stores []gocache.Cache[T],
	conf CacheHealthCheckConfig,
	logger *slog.Logger,
	opts ...Option,
) (gocache.Cache[T], error) {
	if len(stores) == 0 {
		return nil, ErrStoreRequired
	}

	if logger == nil {
		logger = slog.Default()
	}

	result := &CacheManager[T]{
		stores: make([]*store[T], len(stores)),
		logger: logger.With(
			slog.String("type", "cache"),
			slog.String("provider", "manager"),
		),
	}

	types := make([]gocache.CacheType, len(stores))

	for i, cache := range stores {
		result.stores[i] = newStore(cache, conf)
		types[i] = cache.Type()
	}

	var err error

	result.telemetry, err = newTelemetry(types, result.states, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize metrics: %w", err)
	}

	// Close calls the cancel function.
	ctx, cancel := context.WithCancel(context.Background()) //nolint:gosec
	result.cancel = cancel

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

		storeCtx, end := cm.telemetry.start(ctx, i, operationGet)
		value, err := s.cache.Get(storeCtx, key)

		end(err)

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
func (cm *CacheManager[T]) Set(
	ctx context.Context,
	key string,
	value T,
	opts ...gocache.SetOption,
) (bool, error) {
	return cm.write(
		ctx,
		key,
		operationSet,
		func(ctx context.Context, cache gocache.Cache[T]) (bool, error) {
			return cache.Set(ctx, key, value, opts...)
		},
	)
}

// Delete the cache value by key. It returns true if the key was present in the first available store.
//
// If [gocache.WithPrefix] is set, it deletes keys with the prefix from all stores, like Clear.
// Stores that are not available are cleared before they are used again.
func (cm *CacheManager[T]) Delete(
	ctx context.Context,
	key string,
	opts ...gocache.DeleteOption,
) (bool, error) {
	call := func(ctx context.Context, cache gocache.Cache[T]) (bool, error) {
		return cache.Delete(ctx, key, opts...)
	}

	if gocache.NewDeleteOptions(opts...).Prefix {
		return cm.removeAll(ctx, operationDelete, call)
	}

	return cm.write(ctx, key, operationDelete, call)
}

// Clear all stores. Stores that are not available are cleared before they are used again.
// It returns an error if no store can be cleared immediately.
func (cm *CacheManager[T]) Clear(ctx context.Context) error {
	_, err := cm.removeAll(
		ctx,
		operationClear,
		func(ctx context.Context, cache gocache.Cache[T]) (bool, error) {
			return false, cache.Clear(ctx)
		},
	)

	return err
}

// Close stops health checks and closes all stores. It is safe to call more than once.
func (cm *CacheManager[T]) Close(ctx context.Context) {
	cm.cancel()
	cm.wg.Wait()

	err := cm.telemetry.close()
	if err != nil {
		cm.logger.WarnContext(ctx, "failed to unregister metrics", slog.Any("error", err))
	}

	for _, s := range cm.stores {
		s.cache.Close(ctx)
	}
}

// removeAll removes many keys from all stores. Stores that miss it may hold any number of stale keys,
// so they are cleared before they are used again. It returns the result of the first store that succeeds.
func (cm *CacheManager[T]) removeAll(
	ctx context.Context,
	op operation,
	call func(context.Context, gocache.Cache[T]) (bool, error),
) (bool, error) {
	errs := []error{ErrNoAvailableStore}
	succeeded, result := false, false

	for i, s := range cm.stores {
		if !s.isHealthy() {
			s.addAllStale()

			continue
		}

		storeCtx, end := cm.telemetry.start(ctx, i, op)
		present, err := call(storeCtx, s.cache)

		end(err)

		if err == nil {
			if !succeeded {
				succeeded, result = true, present
			}

			continue
		}

		s.addAllStale()
		s.requestCheck()

		if !cm.shouldFallback(ctx, i, err) {
			return false, err
		}

		errs = append(errs, err)
	}

	if succeeded {
		return result, nil
	}

	return false, errors.Join(errs...)
}

func (cm *CacheManager[T]) write(
	ctx context.Context,
	key string,
	op operation,
	call func(context.Context, gocache.Cache[T]) (bool, error),
) (bool, error) {
	errs := []error{ErrNoAvailableStore}

	for i, s := range cm.stores {
		version, ok := s.beginWrite(key, i > 0)
		if !ok {
			continue
		}

		storeCtx, end := cm.telemetry.start(ctx, i, op)
		result, err := call(storeCtx, s.cache)

		end(err)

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
	for i := active + 1; i < len(cm.stores); i++ {
		s := cm.stores[i]
		if !s.isUsed() {
			continue
		}

		storeCtx, end := cm.telemetry.start(ctx, i, operationDelete)
		_, err := s.cache.Delete(storeCtx, key)

		end(err)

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
		cm.reportUnhealthy(ctx, index, err)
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

	startTime := time.Now()
	err := s.probe(ctx)

	if ctx.Err() != nil {
		// The manager is closing.
		return
	}

	cm.telemetry.recordHealthCheck(ctx, index, time.Since(startTime), err)

	changed, err := s.update(ctx, err)
	if changed {
		cm.telemetry.traceHealthChange(ctx, index, startTime, err)
	}

	if changed && err != nil {
		cm.reportUnhealthy(ctx, index, err)
	}

	if changed && err == nil {
		cm.telemetry.recordHealthChange(ctx, index, statusHealthy)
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

func (cm *CacheManager[T]) states() []storeState {
	result := make([]storeState, len(cm.stores))

	for i, status := range cm.Status() {
		result[i].staleKeys = int64(cm.stores[i].staleKeys())

		if status.Healthy {
			result[i].healthy = 1
		}

		if status.Active {
			result[i].active = 1
		}
	}

	return result
}

// reportUnhealthy records that the store has become unhealthy.
func (cm *CacheManager[T]) reportUnhealthy(ctx context.Context, index int, err error) {
	cm.telemetry.recordHealthChange(ctx, index, statusUnhealthy)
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

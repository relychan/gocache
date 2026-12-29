// Package memory implements the in-memory cache store.
package memory

import (
	"context"
	"log/slog"

	"github.com/maypok86/otter/v2"
	"github.com/relychan/rely-cache/gocache"
)

// CacheTypeMemory represents the type of memory cache store.
const CacheTypeMemory = "memory"

// MemoryCache implements the cache store with memory.
type MemoryCache[T any] struct {
	cache *otter.Cache[string, T]
}

// NewMemoryCache creates a memory cache store. It logs to [slog.Default] if the logger is nil.
func NewMemoryCache[T any](
	conf gocache.CacheOptions,
	logger *slog.Logger,
) (gocache.Cache[T], error) {
	if logger == nil {
		logger = slog.Default()
	}

	capacity := conf.GetCapacity()

	opts := &otter.Options[string, T]{
		MaximumSize:     capacity,
		InitialCapacity: min(100, capacity),
		Logger: newDefaultLogger(
			logger.With(
				slog.String("type", "cache"),
				slog.String("provider", "memory"),
			),
		),
	}

	if conf.TTL > 0 {
		opts.ExpiryCalculator = otter.ExpiryWriting[string, T](conf.GetTTL())
	}

	ocache, err := otter.New(opts)
	if err != nil {
		return nil, err
	}

	return &MemoryCache[T]{
		cache: ocache,
	}, nil
}

var _ gocache.Cache[[]byte] = (*MemoryCache[[]byte])(nil)

// Type returns the type name of the cache store.
func (*MemoryCache[T]) Type() gocache.CacheType {
	return CacheTypeMemory
}

// Get the cache value by key.
func (mc *MemoryCache[T]) Get(_ context.Context, key string) (T, error) {
	value, ok := mc.cache.GetIfPresent(key)
	if ok {
		return value, nil
	}

	return value, gocache.ErrCacheMiss
}

// Set adds or replaces the cache value by key and restarts its time-to-live.
// It returns true if the key was newly added.
func (mc *MemoryCache[T]) Set(_ context.Context, key string, value T) (bool, error) {
	_, inserted := mc.cache.Set(key, value)

	return inserted, nil
}

// Delete the cache value by key.
func (mc *MemoryCache[T]) Delete(_ context.Context, key string) (bool, error) {
	_, present := mc.cache.Invalidate(key)

	return present, nil
}

// Clear all cache values.
func (mc *MemoryCache[T]) Clear(_ context.Context) error {
	mc.cache.InvalidateAll()

	return nil
}

// Close discards all cache values and stops the background cleanup. It is safe to call more than once.
func (mc *MemoryCache[T]) Close(_ context.Context) {
	mc.cache.StopAllGoroutines()
	mc.cache.InvalidateAll()
}

// TODO: can remove this after merged this PR https://github.com/maypok86/otter/pull/159
type defaultLogger struct {
	log *slog.Logger
}

func newDefaultLogger(logger *slog.Logger) *defaultLogger {
	return &defaultLogger{
		log: logger,
	}
}

func (dl *defaultLogger) Warn(ctx context.Context, msg string, err error) {
	dl.log.WarnContext(ctx, msg, slog.Any("err", err))
}

func (dl *defaultLogger) Error(ctx context.Context, msg string, err error) {
	dl.log.ErrorContext(ctx, msg, slog.Any("err", err))
}

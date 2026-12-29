// Package memorycache implements the in-memory cache store.
package memorycache

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/maypok86/otter/v2"
	"github.com/relychan/gocache"
)

// CacheTypeMemory represents the type of memory cache store.
const CacheTypeMemory = "memory"

// noExpiry is the duration that otter treats as never.
const noExpiry = time.Duration(math.MaxInt64)

// MemoryCache implements the cache store with memory.
type MemoryCache[T any] struct {
	cache *otter.Cache[string, item[T]]
	ttl   time.Duration
}

// item keeps the time-to-live with the value, so otter sets both of them atomically.
type item[T any] struct {
	value T
	ttl   time.Duration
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

	opts := &otter.Options[string, item[T]]{
		MaximumSize:     capacity,
		InitialCapacity: min(100, capacity),
		Logger: newDefaultLogger(
			logger.With(
				slog.String("type", "cache"),
				slog.String("provider", "memory"),
			),
		),
		ExpiryCalculator: otter.ExpiryWritingFunc(
			func(entry otter.Entry[string, item[T]]) time.Duration {
				if entry.Value.ttl <= 0 {
					return noExpiry
				}

				return entry.Value.ttl
			},
		),
	}

	ocache, err := otter.New(opts)
	if err != nil {
		return nil, err
	}

	return &MemoryCache[T]{
		cache: ocache,
		ttl:   conf.GetTTL(),
	}, nil
}

var _ gocache.Cache[[]byte] = (*MemoryCache[[]byte])(nil)

// Type returns the type name of the cache store.
func (*MemoryCache[T]) Type() gocache.CacheType {
	return CacheTypeMemory
}

// Get the cache value by key.
func (mc *MemoryCache[T]) Get(_ context.Context, key string) (T, error) {
	result, ok := mc.cache.GetIfPresent(key)
	if ok {
		return result.value, nil
	}

	return result.value, gocache.ErrCacheMiss
}

// Set adds or replaces the cache value by key and restarts its time-to-live.
// It returns true if the key was newly added.
func (mc *MemoryCache[T]) Set(
	_ context.Context,
	key string,
	value T,
	opts ...gocache.SetOption,
) (bool, error) {
	options := gocache.NewSetOptions(mc.ttl, opts...)
	_, inserted := mc.cache.Set(key, item[T]{value: value, ttl: options.TTL})

	return inserted, nil
}

// Delete the cache value by key, or all keys with the prefix if [gocache.WithPrefix] is set.
func (mc *MemoryCache[T]) Delete(
	ctx context.Context,
	key string,
	opts ...gocache.DeleteOption,
) (bool, error) {
	if gocache.NewDeleteOptions(opts...).Prefix {
		return mc.deletePrefix(ctx, key)
	}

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

func (mc *MemoryCache[T]) deletePrefix(ctx context.Context, prefix string) (bool, error) {
	found := false

	for key := range mc.cache.Keys() {
		err := ctx.Err()
		if err != nil {
			return found, err
		}

		if !strings.HasPrefix(key, prefix) {
			continue
		}

		_, present := mc.cache.Invalidate(key)
		found = found || present
	}

	return found, nil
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

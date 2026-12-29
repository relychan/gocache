package cacheconfig

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/relychan/gocache"
	"github.com/relychan/gocache/memorycache"
	"github.com/relychan/gocache/rediscache"
	"github.com/relychan/gocache/remotecache"
	"github.com/relychan/gocache/valkeycache"
)

// Options holds optional dependencies of stores. The zero value is ready to use.
type Options[T any] struct {
	remotecache.StoreOptions[T]

	// Logger is used by the memory store. Defaults to [slog.Default].
	Logger *slog.Logger
}

// NewCacheFromConfig creates a cache store from the configuration.
func NewCacheFromConfig[T any](
	ctx context.Context,
	config CacheConfig,
	options Options[T],
) (gocache.Cache[T], error) {
	err := config.Validate()
	if err != nil {
		return nil, err
	}

	switch conf := config.Interface().(type) {
	case *memorycache.MemoryCacheConfig:
		return memorycache.NewMemoryCache[T](conf.CacheOptions, options.Logger)
	case *rediscache.RedisCacheConfig:
		return rediscache.NewRedisCache(ctx, *conf, options.StoreOptions)
	case *valkeycache.ValkeyCacheConfig:
		return valkeycache.NewValkeyCache(ctx, *conf, options.StoreOptions)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedCacheType, config.Type())
	}
}

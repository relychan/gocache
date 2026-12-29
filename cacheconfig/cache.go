package cacheconfig

import (
	"context"
	"fmt"

	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/cloudauth"
	"github.com/relychan/gocache/cache/memorycache"
	"github.com/relychan/gocache/cache/rediscache"
	"github.com/relychan/gocache/cache/remotecache"
	"github.com/relychan/gocache/cache/valkeycache"
)

// Options holds optional dependencies of stores. The zero value is ready to use.
type Options[T any] = remotecache.StoreOptions[T]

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

	return newStore(ctx, config, options, false)
}

// newStore creates the store. Remote stores connect lazily if it is enabled by either the config or the parameter.
func newStore[T any](
	ctx context.Context,
	config CacheConfig,
	options Options[T],
	lazyConnect bool,
) (gocache.Cache[T], error) {
	switch conf := config.Interface().(type) {
	case *memorycache.MemoryCacheConfig:
		return memorycache.NewMemoryCache[T](conf.CacheOptions, options.Logger)
	case *rediscache.RedisCacheConfig:
		redisConf := *conf
		redisConf.LazyConnect = conf.LazyConnect || lazyConnect

		options, err := withCloudAuth(ctx, conf.ServerConfig, options)
		if err != nil {
			return nil, err
		}

		return rediscache.NewRedisCache(ctx, redisConf, options)
	case *valkeycache.ValkeyCacheConfig:
		valkeyConf := *conf
		valkeyConf.LazyConnect = conf.LazyConnect || lazyConnect

		options, err := withCloudAuth(ctx, conf.ServerConfig, options)
		if err != nil {
			return nil, err
		}

		return valkeycache.NewValkeyCache(ctx, valkeyConf, options)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedCacheType, config.Type())
	}
}

// withCloudAuth sets the credentials provider of the auth config, if there is any.
func withCloudAuth[T any](
	ctx context.Context,
	conf remotecache.ServerConfig,
	options Options[T],
) (Options[T], error) {
	if conf.Auth == nil {
		return options, nil
	}

	provider, err := cloudauth.NewCredentialsProvider(ctx, conf, options.GetEnv)
	if err != nil {
		return options, err
	}

	options.CredentialsProvider = provider

	return options, nil
}

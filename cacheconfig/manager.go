package cacheconfig

import (
	"context"
	"fmt"

	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cachemanager"
)

// CacheManagerConfig represents configurations of the cache manager.
type CacheManagerConfig struct {
	// Stores in the order of preference. Remote stores always connect lazily,
	// so the manager can start while some of them are unavailable.
	Stores []CacheConfig `json:"stores" jsonschema:"minItems=1" yaml:"stores"`
	// Configurations of health checks.
	HealthCheck cachemanager.CacheHealthCheckConfig `json:"healthCheck,omitzero" yaml:"healthCheck,omitempty"`
}

// Validate checks if the config is valid. It does not evaluate environment variables.
func (mc CacheManagerConfig) Validate() error {
	if len(mc.Stores) == 0 {
		return cachemanager.ErrStoreRequired
	}

	for i, config := range mc.Stores {
		err := config.Validate()
		if err != nil {
			return fmt.Errorf("stores[%d]: %w", i, err)
		}
	}

	return nil
}

// NewCacheManagerFromConfig creates a cache manager and its stores from the configuration.
func NewCacheManagerFromConfig[T any](
	ctx context.Context,
	conf CacheManagerConfig,
	options Options[T],
	opts ...cachemanager.Option,
) (gocache.Cache[T], error) {
	err := conf.Validate()
	if err != nil {
		return nil, err
	}

	stores := make([]gocache.Cache[T], 0, len(conf.Stores))

	for i, config := range conf.Stores {
		store, err := newStore(ctx, config, options, true)
		if err != nil {
			closeStores(ctx, stores)

			return nil, fmt.Errorf("stores[%d]: %w", i, err)
		}

		stores = append(stores, store)
	}

	manager, err := cachemanager.NewCacheManager(stores, conf.HealthCheck, options.Logger, opts...)
	if err != nil {
		closeStores(ctx, stores)

		return nil, err
	}

	return manager, nil
}

func closeStores[T any](ctx context.Context, stores []gocache.Cache[T]) {
	for _, store := range stores {
		store.Close(ctx)
	}
}

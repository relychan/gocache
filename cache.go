// Package gocache defines a generic cache interface and its common options.
package gocache

import (
	"context"
	"errors"
	"time"

	"github.com/relychan/goutils"
)

// TODO: https://github.com/tailscale/tailscale/blob/main/net/dnscache/dnscache.go

// ErrCacheMiss represents the cache miss error.
var ErrCacheMiss = errors.New("cache_miss")

// ErrInvalidValue occurs when a value can not be encoded or decoded. The store itself is working.
var ErrInvalidValue = errors.New("invalid cache value")

// CacheType represents the type enum of the cache store.
type CacheType string

// Cache represents a key-value cache store. Implementations must be safe for concurrent use.
//
// Values are not guaranteed to be copied. If T is a reference type such as a slice, map or pointer,
// do not modify a value after passing it to Set or receiving it from Get.
type Cache[T any] interface {
	// Type returns the type of the cache store.
	Type() CacheType
	// Get returns the cache value by key. It returns ErrCacheMiss if the key is absent or expired.
	Get(ctx context.Context, key string) (T, error)
	// Set adds or replaces the cache value by key and restarts its time-to-live.
	// It returns true if the key was newly added, or false if an existing value was replaced.
	// Use WithTTL to override the default time-to-live of the store.
	Set(ctx context.Context, key string, value T, opts ...SetOption) (bool, error)
	// Delete removes the cache value by key. It returns true if the key was present.
	// Use WithPrefix to remove all keys with a prefix. It returns true if any of them was present.
	Delete(ctx context.Context, key string, opts ...DeleteOption) (bool, error)
	// Clear invalidates all cache values.
	Clear(ctx context.Context) error
	// Close stops background work and releases resources. The cache should not be used afterwards.
	Close(ctx context.Context)
}

// HealthChecker is an optional interface of cache stores that depend on an external service.
type HealthChecker interface {
	// HealthCheck returns an error if the store is not able to serve requests.
	HealthCheck(ctx context.Context) error
}

// CacheConfig abstracts the configuration of a cache store.
type CacheConfig interface {
	// Type returns the type of the cache store.
	Type() CacheType
	// Validate checks if the config is valid.
	Validate() error
}

// CacheOptions implements common options of the cache store.
type CacheOptions struct {
	// Maximum number of items in the cache. Defaults to 10,000 if it is zero or negative.
	Capacity int `json:"capacity,omitempty" jsonschema:"minimum=0,default=10000" yaml:"capacity,omitempty"`
	// Time-to-live of cache items, counted from the last write.
	// Items do not expire if it is zero or negative.
	TTL goutils.Duration `json:"ttl,omitempty" yaml:"ttl,omitempty"`
}

// GetCapacity returns the capacity. Defaults to 10,000.
func (csc CacheOptions) GetCapacity() int {
	if csc.Capacity <= 0 {
		return 10_000
	}

	return csc.Capacity
}

// GetTTL returns the TTL. There is no default: items do not expire if it is zero or negative.
func (csc CacheOptions) GetTTL() time.Duration {
	return time.Duration(csc.TTL)
}

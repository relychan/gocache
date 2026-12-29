// Package rediscache implements the cache store with Redis.
package rediscache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/relychan/gocache"
	"github.com/relychan/gocache/remotecache"
)

const (
	// CacheTypeRedis represents the type of Redis cache store.
	CacheTypeRedis = "redis"

	scanCount = 1000
)

// RedisCache implements the cache store with Redis 6.2 or later.
type RedisCache[T any] struct {
	client redis.UniversalClient
	codec  remotecache.Codec[T]
	keys   remotecache.Keyspace
	ttl    time.Duration
}

// NewRedisCache creates a Redis cache store. It returns an error if the server can not be reached.
func NewRedisCache[T any](
	ctx context.Context,
	conf RedisCacheConfig,
	options remotecache.StoreOptions[T],
) (gocache.Cache[T], error) {
	err := conf.Validate()
	if err != nil {
		return nil, err
	}

	server, err := conf.Resolve(options.GetEnv)
	if err != nil {
		return nil, err
	}

	// The cluster mode can also be enabled by addresses, which are unknown until they are evaluated.
	if server.Mode == remotecache.ModeCluster && conf.DB != 0 {
		return nil, errDatabaseWithCluster
	}

	client := redis.NewUniversalClient(newClientOptions(conf, server))

	err = client.Ping(ctx).Err()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("failed to connect to redis: %w", err), client.Close())
	}

	return &RedisCache[T]{
		client: client,
		codec:  options.GetCodec(),
		keys:   remotecache.NewKeyspace(conf.KeyPrefix),
		ttl:    conf.GetTTL(),
	}, nil
}

var _ gocache.Cache[[]byte] = (*RedisCache[[]byte])(nil)

// Type returns the type name of the cache store.
func (*RedisCache[T]) Type() gocache.CacheType {
	return CacheTypeRedis
}

// Get the cache value by key.
func (rc *RedisCache[T]) Get(ctx context.Context, key string) (T, error) {
	var empty T

	data, err := rc.client.Get(ctx, rc.keys.Key(key)).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return empty, gocache.ErrCacheMiss
		}

		return empty, err
	}

	value, err := rc.codec.Decode(data)
	if err != nil {
		return empty, fmt.Errorf("failed to decode the cache value: %w", err)
	}

	return value, nil
}

// Set adds or replaces the cache value by key and restarts its time-to-live.
// It returns true if the key was newly added.
func (rc *RedisCache[T]) Set(ctx context.Context, key string, value T) (bool, error) {
	data, err := rc.codec.Encode(value)
	if err != nil {
		return false, fmt.Errorf("failed to encode the cache value: %w", err)
	}

	// The GET option returns the previous value, or nil if the key did not exist.
	err = rc.client.SetArgs(ctx, rc.keys.Key(key), data, redis.SetArgs{
		TTL: rc.ttl,
		Get: true,
	}).Err()
	if errors.Is(err, redis.Nil) {
		return true, nil
	}

	return false, err
}

// Delete the cache value by key.
func (rc *RedisCache[T]) Delete(ctx context.Context, key string) (bool, error) {
	count, err := rc.client.Unlink(ctx, rc.keys.Key(key)).Result()

	return count > 0, err
}

// Clear removes all keys with the configured prefix. Values that are written while it is running may remain.
func (rc *RedisCache[T]) Clear(ctx context.Context) error {
	cluster, ok := rc.client.(*redis.ClusterClient)
	if !ok {
		return rc.clearNode(ctx, rc.client)
	}

	return cluster.ForEachMaster(ctx, func(ctx context.Context, node *redis.Client) error {
		return rc.clearNode(ctx, node)
	})
}

// Close closes connections to the server. Values remain in the server. It is safe to call more than once.
func (rc *RedisCache[T]) Close(_ context.Context) {
	_ = rc.client.Close()
}

func (rc *RedisCache[T]) clearNode(ctx context.Context, node redis.Cmdable) error {
	var cursor uint64

	for {
		keys, next, err := node.Scan(ctx, cursor, rc.keys.Pattern(), scanCount).Result()
		if err != nil {
			return err
		}

		if len(keys) > 0 {
			// Keys may belong to different slots, so they can not be deleted in one command.
			// The pipeline uses the root client to follow redirections if slots are migrating.
			_, err = rc.client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
				for _, key := range keys {
					pipe.Unlink(ctx, key)
				}

				return nil
			})
			if err != nil {
				return err
			}
		}

		if next == 0 {
			return nil
		}

		cursor = next
	}
}

func newClientOptions(
	conf RedisCacheConfig,
	server *remotecache.Server,
) *redis.UniversalOptions {
	options := &redis.UniversalOptions{
		Addrs:                 server.Addresses,
		IsClusterMode:         server.Mode == remotecache.ModeCluster,
		Username:              server.Credentials.Username,
		Password:              server.Credentials.Password,
		SentinelUsername:      server.SentinelCredentials.Username,
		SentinelPassword:      server.SentinelCredentials.Password,
		DB:                    conf.DB,
		ClientName:            conf.ClientName,
		TLSConfig:             server.TLS,
		DialTimeout:           conf.GetDialTimeout(),
		ReadTimeout:           time.Duration(conf.ReadTimeout),
		WriteTimeout:          time.Duration(conf.WriteTimeout),
		ContextTimeoutEnabled: true,
		MaxRetries:            conf.MaxRetries,
		PoolSize:              conf.PoolSize,
		PoolTimeout:           time.Duration(conf.PoolTimeout),
		MinIdleConns:          conf.MinIdleConns,
		MaxIdleConns:          conf.MaxIdleConns,
		MaxActiveConns:        conf.MaxActiveConns,
		ConnMaxIdleTime:       time.Duration(conf.ConnMaxIdleTime),
		ConnMaxLifetime:       time.Duration(conf.ConnMaxLifetime),
	}

	if conf.Sentinel != nil {
		options.MasterName = conf.Sentinel.MasterName
	}

	return options
}

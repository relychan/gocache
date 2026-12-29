// Package rediscache implements the cache store with Redis.
package rediscache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/remotecache"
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
	// timeout of each Get and Set call, and each Delete call of a single key.
	timeout time.Duration
}

// NewRedisCache creates a Redis cache store. It returns an error if the server can not be reached,
// unless LazyConnect is enabled.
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

	credentials, err := conf.NewCredentialsCache(options.CredentialsProvider)
	if err != nil {
		return nil, err
	}

	clientOptions := newClientOptions(conf, server)
	if credentials != nil {
		clientOptions.StreamingCredentialsProvider = &credentialsStream{
			cache:  credentials,
			logger: options.GetLogger(),
		}
	}

	client := redis.NewUniversalClient(clientOptions)

	result := &RedisCache[T]{
		client:  client,
		codec:   options.GetCodec(),
		keys:    remotecache.NewKeyspace(conf.KeyPrefix),
		ttl:     conf.GetTTL(),
		timeout: conf.GetOperationTimeout(),
	}

	if conf.LazyConnect {
		// The client connects on demand, so the check is only useful for reporting problems early.
		err = result.HealthCheck(ctx)
		if err != nil {
			options.GetLogger().
				WarnContext(ctx, "redis is unavailable, will retry later", slog.Any("error", err))
		}

		return result, nil
	}

	err = client.Ping(ctx).Err()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("failed to connect to redis: %w", err), client.Close())
	}

	return result, nil
}

var (
	_ gocache.Cache[[]byte] = (*RedisCache[[]byte])(nil)
	_ gocache.HealthChecker = (*RedisCache[[]byte])(nil)
)

// Type returns the type name of the cache store.
func (*RedisCache[T]) Type() gocache.CacheType {
	return CacheTypeRedis
}

// Get the cache value by key.
func (rc *RedisCache[T]) Get(ctx context.Context, key string) (T, error) {
	var empty T

	ctx, cancel := context.WithTimeout(ctx, rc.timeout)
	defer cancel()

	data, err := rc.client.Get(ctx, rc.keys.Key(key)).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return empty, gocache.ErrCacheMiss
		}

		return empty, rc.handleError(ctx, err)
	}

	value, err := rc.codec.Decode(data)
	if err != nil {
		return empty, fmt.Errorf("%w: failed to decode: %w", gocache.ErrInvalidValue, err)
	}

	return value, nil
}

// Set adds or replaces the cache value by key and restarts its time-to-live.
// It returns true if the key was newly added.
func (rc *RedisCache[T]) Set(
	ctx context.Context,
	key string,
	value T,
	opts ...gocache.SetOption,
) (bool, error) {
	data, err := rc.codec.Encode(value)
	if err != nil {
		return false, fmt.Errorf("%w: failed to encode: %w", gocache.ErrInvalidValue, err)
	}

	ctx, cancel := context.WithTimeout(ctx, rc.timeout)
	defer cancel()

	// The GET option returns the previous value, or nil if the key did not exist.
	err = rc.client.SetArgs(ctx, rc.keys.Key(key), data, redis.SetArgs{
		TTL: gocache.NewSetOptions(rc.ttl, opts...).TTL,
		Get: true,
	}).Err()
	if errors.Is(err, redis.Nil) {
		return true, nil
	}

	return false, rc.handleError(ctx, err)
}

// Delete the cache value by key, or all keys with the prefix if [gocache.WithPrefix] is set.
// Deleting a prefix is limited by the context only.
func (rc *RedisCache[T]) Delete(
	ctx context.Context,
	key string,
	opts ...gocache.DeleteOption,
) (bool, error) {
	if gocache.NewDeleteOptions(opts...).Prefix {
		return rc.deletePattern(ctx, rc.keys.PrefixPattern(key))
	}

	ctx, cancel := context.WithTimeout(ctx, rc.timeout)
	defer cancel()

	count, err := rc.client.Unlink(ctx, rc.keys.Key(key)).Result()

	return count > 0, rc.handleError(ctx, err)
}

// HealthCheck checks if the server responds.
func (rc *RedisCache[T]) HealthCheck(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, rc.timeout)
	defer cancel()

	return rc.handleError(ctx, rc.client.Ping(ctx).Err())
}

// Clear removes all keys with the configured prefix. Values that are written while it is running may remain.
func (rc *RedisCache[T]) Clear(ctx context.Context) error {
	_, err := rc.deletePattern(ctx, rc.keys.Pattern())

	return err
}

// Close closes connections to the server. Values remain in the server. It is safe to call more than once.
func (rc *RedisCache[T]) Close(_ context.Context) {
	_ = rc.client.Close()
}

// handleError refreshes the cluster topology if a node can not be reached, so the next call finds the new primary.
// go-redis does it only after it gives up dialing, which never happens if the operation timeout is shorter.
func (rc *RedisCache[T]) handleError(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}

	if _, ok := errors.AsType[redis.Error](err); ok {
		// The node is reachable. go-redis handles redirections.
		return err
	}

	if cluster, ok := rc.client.(*redis.ClusterClient); ok {
		// It runs in the background, and concurrent requests share one refresh.
		cluster.ReloadState(ctx)
	}

	return err
}

// deletePattern removes all keys that match the pattern on every node. It returns true if any key was present.
func (rc *RedisCache[T]) deletePattern(ctx context.Context, pattern string) (bool, error) {
	// Nodes of the cluster are scanned concurrently.
	var deleted atomic.Int64

	cluster, ok := rc.client.(*redis.ClusterClient)
	if !ok {
		err := rc.deleteNodePattern(ctx, rc.client, pattern, &deleted)

		return deleted.Load() > 0, err
	}

	err := cluster.ForEachMaster(ctx, func(ctx context.Context, node *redis.Client) error {
		return rc.deleteNodePattern(ctx, node, pattern, &deleted)
	})

	return deleted.Load() > 0, rc.handleError(ctx, err)
}

func (rc *RedisCache[T]) deleteNodePattern(
	ctx context.Context,
	node redis.Cmdable,
	pattern string,
	deleted *atomic.Int64,
) error {
	var cursor uint64

	for {
		keys, next, err := node.Scan(ctx, cursor, pattern, scanCount).Result()
		if err != nil {
			return err
		}

		if len(keys) > 0 {
			// Keys may belong to different slots, so they can not be deleted in one command.
			// The pipeline uses the root client to follow redirections if slots are migrating.
			commands, err := rc.client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
				for _, key := range keys {
					pipe.Unlink(ctx, key)
				}

				return nil
			})
			if err != nil {
				return err
			}

			for _, command := range commands {
				if count, ok := command.(*redis.IntCmd); ok {
					deleted.Add(count.Val())
				}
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

	if options.IsClusterMode {
		// Do not dial a dead node repeatedly, because a replica may have taken over.
		// The cluster client retries with the new topology instead.
		options.DialerRetries = 1
	}

	if conf.Sentinel != nil {
		options.MasterName = conf.Sentinel.MasterName
	}

	return options
}

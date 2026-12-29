// Package valkeycache implements the cache store with Valkey.
package valkeycache

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/remotecache"
	"github.com/valkey-io/valkey-go"
)

const (
	// CacheTypeValkey represents the type of Valkey cache store.
	CacheTypeValkey = "valkey"

	scanCount = 1000

	// Sentinel events can be missed, so valkey-go recommends refreshing the topology periodically.
	sentinelRefreshInterval = 5 * time.Second
)

// ValkeyCache implements the cache store with Valkey.
type ValkeyCache[T any] struct {
	connector *connector
	codec     remotecache.Codec[T]
	keys      remotecache.Keyspace
	ttl       time.Duration
	// timeout of each Get and Set call, and each Delete call of a single key.
	timeout time.Duration
}

// NewValkeyCache creates a Valkey cache store. It returns an error if the server can not be reached,
// unless LazyConnect is enabled.
func NewValkeyCache[T any](
	ctx context.Context,
	conf ValkeyCacheConfig,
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

	credentials, err := conf.NewCredentialsCache(options.CredentialsProvider)
	if err != nil {
		return nil, err
	}

	option := newClientOption(conf, server)
	if credentials != nil {
		option.AuthCredentialsFn = newAuthCredentialsFn(credentials, conf.GetDialTimeout())
	}

	result := &ValkeyCache[T]{
		connector: &connector{
			connect: func() (valkey.Client, error) { return valkey.NewClient(option) },
		},
		codec:   options.GetCodec(),
		keys:    remotecache.NewKeyspace(conf.KeyPrefix),
		ttl:     conf.GetTTL(),
		timeout: conf.GetOperationTimeout(),
	}

	if conf.LazyConnect {
		err = result.HealthCheck(ctx)
		if err != nil {
			options.GetLogger().
				WarnContext(ctx, "valkey is unavailable, will retry later", slog.Any("error", err))
		}

		return result, nil
	}

	err = result.ping(ctx)
	if err != nil {
		result.Close(ctx)

		return nil, fmt.Errorf("failed to connect to valkey: %w", err)
	}

	return result, nil
}

var (
	_ gocache.Cache[[]byte] = (*ValkeyCache[[]byte])(nil)
	_ gocache.HealthChecker = (*ValkeyCache[[]byte])(nil)
)

// Type returns the type name of the cache store.
func (*ValkeyCache[T]) Type() gocache.CacheType {
	return CacheTypeValkey
}

// Get the cache value by key.
func (vc *ValkeyCache[T]) Get(ctx context.Context, key string) (T, error) {
	var empty T

	ctx, cancel := context.WithTimeout(ctx, vc.timeout)
	defer cancel()

	client, err := vc.connector.get(ctx)
	if err != nil {
		return empty, err
	}

	data, err := client.Do(ctx, client.B().Get().Key(vc.keys.Key(key)).Build()).ToString()
	if err != nil {
		if valkey.IsValkeyNil(err) {
			return empty, gocache.ErrCacheMiss
		}

		return empty, err
	}

	// Copy the data because AsBytes of valkey-go returns read-only memory, but codecs may return it to callers.
	value, err := vc.codec.Decode([]byte(data))
	if err != nil {
		return empty, fmt.Errorf("%w: failed to decode: %w", gocache.ErrInvalidValue, err)
	}

	return value, nil
}

// Set adds or replaces the cache value by key and restarts its time-to-live.
// It returns true if the key was newly added.
func (vc *ValkeyCache[T]) Set(
	ctx context.Context,
	key string,
	value T,
	opts ...gocache.SetOption,
) (bool, error) {
	data, err := vc.codec.Encode(value)
	if err != nil {
		return false, fmt.Errorf("%w: failed to encode: %w", gocache.ErrInvalidValue, err)
	}

	ctx, cancel := context.WithTimeout(ctx, vc.timeout)
	defer cancel()

	client, err := vc.connector.get(ctx)
	if err != nil {
		return false, err
	}

	// The GET option returns the previous value, or nil if the key did not exist.
	builder := client.B().Set().Key(vc.keys.Key(key)).Value(string(data)).Get()

	var command valkey.Completed

	ttl := gocache.NewSetOptions(vc.ttl, opts...).TTL
	if ttl > 0 {
		// The server rejects 0, which is the result of truncating a shorter duration to milliseconds.
		command = builder.Px(max(ttl, time.Millisecond)).Build()
	} else {
		command = builder.Build()
	}

	err = client.Do(ctx, command).Error()
	if valkey.IsValkeyNil(err) {
		return true, nil
	}

	return false, err
}

// Delete the cache value by key, or all keys with the prefix if [gocache.WithPrefix] is set.
// Deleting a prefix is limited by the context only.
func (vc *ValkeyCache[T]) Delete(
	ctx context.Context,
	key string,
	opts ...gocache.DeleteOption,
) (bool, error) {
	if gocache.NewDeleteOptions(opts...).Prefix {
		return vc.deletePattern(ctx, vc.keys.PrefixPattern(key))
	}

	ctx, cancel := context.WithTimeout(ctx, vc.timeout)
	defer cancel()

	client, err := vc.connector.get(ctx)
	if err != nil {
		return false, err
	}

	count, err := client.Do(ctx, client.B().Unlink().Key(vc.keys.Key(key)).Build()).AsInt64()

	return count > 0, err
}

// HealthCheck checks if the server responds.
func (vc *ValkeyCache[T]) HealthCheck(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, vc.timeout)
	defer cancel()

	return vc.ping(ctx)
}

// Clear removes all keys with the configured prefix. Values that are written while it is running may remain.
func (vc *ValkeyCache[T]) Clear(ctx context.Context) error {
	_, err := vc.deletePattern(ctx, vc.keys.Pattern())

	return err
}

// Close closes connections to the server. Values remain in the server. It is safe to call more than once.
func (vc *ValkeyCache[T]) Close(_ context.Context) {
	vc.connector.close()
}

// deletePattern removes all keys that match the pattern on every node. It returns true if any key was present.
func (vc *ValkeyCache[T]) deletePattern(ctx context.Context, pattern string) (bool, error) {
	client, err := vc.connector.get(ctx)
	if err != nil {
		return false, err
	}

	found := false

	// Nodes include replicas of the cluster. Scanning them is redundant but harmless,
	// because keys are always deleted through the root client which routes commands to primaries.
	for _, node := range client.Nodes() {
		deleted, err := vc.deleteNodePattern(ctx, client, node, pattern)
		found = found || deleted

		if err != nil {
			return found, err
		}
	}

	return found, nil
}

func (vc *ValkeyCache[T]) ping(ctx context.Context) error {
	client, err := vc.connector.get(ctx)
	if err != nil {
		return err
	}

	return client.Do(ctx, client.B().Ping().Build()).Error()
}

func (*ValkeyCache[T]) deleteNodePattern(
	ctx context.Context,
	client valkey.Client,
	node valkey.Client,
	pattern string,
) (bool, error) {
	var cursor uint64

	found := false

	for {
		entry, err := node.Do(
			ctx,
			node.B().Scan().Cursor(cursor).Match(pattern).Count(scanCount).Build(),
		).AsScanEntry()
		if err != nil {
			return found, err
		}

		// Keys may belong to different slots, so they can not be deleted in one command.
		commands := make(valkey.Commands, 0, len(entry.Elements))
		for _, key := range entry.Elements {
			commands = append(commands, client.B().Unlink().Key(key).Build())
		}

		for _, result := range client.DoMulti(ctx, commands...) {
			count, err := result.AsInt64()
			if err != nil {
				return found, err
			}

			found = found || count > 0
		}

		if entry.Cursor == 0 {
			return found, nil
		}

		cursor = entry.Cursor
	}
}

func newClientOption(conf ValkeyCacheConfig, server *remotecache.Server) valkey.ClientOption {
	dialer := net.Dialer{Timeout: conf.GetDialTimeout()}

	option := valkey.ClientOption{
		InitAddress:       server.Addresses,
		ForceSingleClient: server.Mode == remotecache.ModeStandalone,
		Username:          server.Credentials.Username,
		Password:          server.Credentials.Password,
		SelectDB:          conf.DB,
		ClientName:        conf.ClientName,
		TLSConfig:         server.TLS,
		Dialer:            dialer,
		ConnWriteTimeout:  time.Duration(conf.ConnWriteTimeout),
		ConnLifetime:      time.Duration(conf.ConnLifetime),
		PipelineMultiplex: conf.PipelineMultiplex,
		// The store does not use client-side caching, so tracking keys on the server is unnecessary.
		DisableCache: true,
	}

	if conf.Sentinel != nil {
		option.Sentinel = valkey.SentinelOption{
			Dialer:                  dialer,
			TLSConfig:               server.TLS,
			MasterSet:               conf.Sentinel.MasterName,
			Username:                server.SentinelCredentials.Username,
			Password:                server.SentinelCredentials.Password,
			ClientName:              conf.ClientName,
			TopologyRefreshInterval: sentinelRefreshInterval,
		}
	}

	return option
}

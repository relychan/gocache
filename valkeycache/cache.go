// Package valkeycache implements the cache store with Valkey.
package valkeycache

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/relychan/gocache"
	"github.com/relychan/gocache/remotecache"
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
	client valkey.Client
	codec  remotecache.Codec[T]
	keys   remotecache.Keyspace
	ttl    time.Duration
}

// NewValkeyCache creates a Valkey cache store. It returns an error if the server can not be reached.
// Dialing is limited by the dial timeout of the config, not by the context.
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

	client, err := valkey.NewClient(newClientOption(conf, server))
	if err != nil {
		return nil, fmt.Errorf("failed to connect to valkey: %w", err)
	}

	err = client.Do(ctx, client.B().Ping().Build()).Error()
	if err != nil {
		client.Close()

		return nil, fmt.Errorf("failed to connect to valkey: %w", err)
	}

	return &ValkeyCache[T]{
		client: client,
		codec:  options.GetCodec(),
		keys:   remotecache.NewKeyspace(conf.KeyPrefix),
		ttl:    conf.GetTTL(),
	}, nil
}

var _ gocache.Cache[[]byte] = (*ValkeyCache[[]byte])(nil)

// Type returns the type name of the cache store.
func (*ValkeyCache[T]) Type() gocache.CacheType {
	return CacheTypeValkey
}

// Get the cache value by key.
func (vc *ValkeyCache[T]) Get(ctx context.Context, key string) (T, error) {
	var empty T

	data, err := vc.client.Do(ctx, vc.client.B().Get().Key(vc.keys.Key(key)).Build()).ToString()
	if err != nil {
		if valkey.IsValkeyNil(err) {
			return empty, gocache.ErrCacheMiss
		}

		return empty, err
	}

	// Copy the data because AsBytes of valkey-go returns read-only memory, but codecs may return it to callers.
	value, err := vc.codec.Decode([]byte(data))
	if err != nil {
		return empty, fmt.Errorf("failed to decode the cache value: %w", err)
	}

	return value, nil
}

// Set adds or replaces the cache value by key and restarts its time-to-live.
// It returns true if the key was newly added.
func (vc *ValkeyCache[T]) Set(ctx context.Context, key string, value T) (bool, error) {
	data, err := vc.codec.Encode(value)
	if err != nil {
		return false, fmt.Errorf("failed to encode the cache value: %w", err)
	}

	// The GET option returns the previous value, or nil if the key did not exist.
	builder := vc.client.B().Set().Key(vc.keys.Key(key)).Value(string(data)).Get()

	var command valkey.Completed

	if vc.ttl > 0 {
		command = builder.Px(vc.ttl).Build()
	} else {
		command = builder.Build()
	}

	err = vc.client.Do(ctx, command).Error()
	if valkey.IsValkeyNil(err) {
		return true, nil
	}

	return false, err
}

// Delete the cache value by key.
func (vc *ValkeyCache[T]) Delete(ctx context.Context, key string) (bool, error) {
	count, err := vc.client.Do(ctx, vc.client.B().Unlink().Key(vc.keys.Key(key)).Build()).AsInt64()

	return count > 0, err
}

// Clear removes all keys with the configured prefix. Values that are written while it is running may remain.
func (vc *ValkeyCache[T]) Clear(ctx context.Context) error {
	// Nodes include replicas of the cluster. Scanning them is redundant but harmless,
	// because keys are always deleted through the root client which routes commands to primaries.
	for _, node := range vc.client.Nodes() {
		err := vc.clearNode(ctx, node)
		if err != nil {
			return err
		}
	}

	return nil
}

// Close closes connections to the server. Values remain in the server. It is safe to call more than once.
func (vc *ValkeyCache[T]) Close(_ context.Context) {
	vc.client.Close()
}

func (vc *ValkeyCache[T]) clearNode(ctx context.Context, node valkey.Client) error {
	var cursor uint64

	for {
		entry, err := node.Do(
			ctx,
			node.B().Scan().Cursor(cursor).Match(vc.keys.Pattern()).Count(scanCount).Build(),
		).AsScanEntry()
		if err != nil {
			return err
		}

		// Keys may belong to different slots, so they can not be deleted in one command.
		commands := make(valkey.Commands, 0, len(entry.Elements))
		for _, key := range entry.Elements {
			commands = append(commands, vc.client.B().Unlink().Key(key).Build())
		}

		for _, result := range vc.client.DoMulti(ctx, commands...) {
			err := result.Error()
			if err != nil {
				return err
			}
		}

		if entry.Cursor == 0 {
			return nil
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

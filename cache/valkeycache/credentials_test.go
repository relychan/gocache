package valkeycache

import (
	"context"
	"errors"
	"testing"

	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/remotecache"
	"github.com/relychan/gocache/internal/cachetest"
)

func TestNewValkeyCache_TokenRenewal(t *testing.T) {
	cachetest.TestTokenRenewal(
		t,
		func(address string, provider remotecache.CredentialsProvider) gocache.Cache[string] {
			cache, err := NewValkeyCache(
				context.Background(),
				ValkeyCacheConfig{
					ServerConfig:           serverConfig(address),
					ValkeyConnectionConfig: ValkeyConnectionConfig{},
				},
				remotecache.StoreOptions[string]{CredentialsProvider: provider},
			)
			if err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() { cache.Close(context.Background()) })

			return cache
		},
	)
}

func TestNewValkeyCache_AuthWithoutProvider(t *testing.T) {
	server := serverConfig("localhost:1")
	server.Auth = &remotecache.CacheAuthConfig{GCP: &remotecache.CacheGCPAuthConfig{}}

	_, err := NewValkeyCache(
		context.Background(),
		ValkeyCacheConfig{ServerConfig: server},
		remotecache.StoreOptions[string]{},
	)
	if !errors.Is(err, remotecache.ErrCredentialsProviderRequired) {
		t.Errorf("got %v, want ErrCredentialsProviderRequired", err)
	}
}

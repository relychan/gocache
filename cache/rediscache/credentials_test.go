package rediscache

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/redis/go-redis/v9/auth"
	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/remotecache"
	"github.com/relychan/gocache/internal/cachetest"
)

func TestNewRedisCache_TokenRenewal(t *testing.T) {
	cachetest.TestTokenRenewal(
		t,
		func(address string, provider remotecache.CredentialsProvider) gocache.Cache[string] {
			cache, err := NewRedisCache(
				context.Background(),
				RedisCacheConfig{
					ServerConfig:    serverConfig(address),
					RedisPoolConfig: RedisPoolConfig{PoolSize: 1},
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

func TestNewRedisCache_AuthWithoutProvider(t *testing.T) {
	server := serverConfig("localhost:1")
	server.Auth = &remotecache.CacheAuthConfig{GCP: &remotecache.CacheGCPAuthConfig{}}

	_, err := NewRedisCache(
		context.Background(),
		RedisCacheConfig{ServerConfig: server},
		remotecache.StoreOptions[string]{},
	)
	if !errors.Is(err, remotecache.ErrCredentialsProviderRequired) {
		t.Errorf("got %v, want ErrCredentialsProviderRequired", err)
	}
}

type fakeListener struct{ passwords []string }

func (fl *fakeListener) OnNext(credentials auth.Credentials) {
	_, password := credentials.BasicAuth()
	fl.passwords = append(fl.passwords, password)
}

func (*fakeListener) OnError(error) {}

func TestCredentialsStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		count := 0
		stream := &credentialsStream{
			logger: slog.New(slog.DiscardHandler),
			cache: remotecache.NewCredentialsCache(remotecache.CredentialsProviderFunc(
				func(context.Context) (remotecache.Credentials, error) {
					count++
					// The provider recovers after the first token expires.
					if count > 1 && count < 100 {
						return remotecache.Credentials{}, errors.New("unavailable")
					}

					return remotecache.Credentials{
						Password:  strconv.Itoa(count),
						ExpiresAt: time.Now().Add(time.Hour),
					}, nil
				},
			)),
		}
		first, second := &fakeListener{}, &fakeListener{}

		_, unsubscribe, err := stream.Subscribe(first)
		if err != nil {
			t.Fatal(err)
		}

		_, unsubscribeSecond, err := stream.Subscribe(second)
		if err != nil {
			t.Fatal(err)
		}

		if err := unsubscribeSecond(); err != nil {
			t.Fatal(err)
		}

		time.Sleep(90 * time.Minute)
		synctest.Wait()

		if !slices.Equal(first.passwords, []string{"100"}) || len(second.passwords) != 0 {
			t.Errorf("got %v and %v", first.passwords, second.passwords)
		}

		// Unsubscribing is idempotent and stops the timer.
		for range 2 {
			if err := unsubscribe(); err != nil {
				t.Fatal(err)
			}
		}

		time.Sleep(24 * time.Hour)

		if count != 100 {
			t.Errorf(
				"the provider was called %d times after all connections were closed",
				count-100,
			)
		}
	})
}

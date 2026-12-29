package valkeycache

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hasura/goenvconf"
	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/remotecache"
	"github.com/relychan/gocache/internal/cachetest"
	"github.com/relychan/goutils"
)

func serverConfig(address string) remotecache.ServerConfig {
	return remotecache.ServerConfig{
		Addresses: goenvconf.NewEnvStringSliceValue([]string{address}),
		KeyPrefix: "test",
	}
}

func newCache[T any](t *testing.T, server remotecache.ServerConfig) gocache.Cache[T] {
	t.Helper()

	cache, err := NewValkeyCache(
		context.Background(),
		ValkeyCacheConfig{ServerConfig: server},
		remotecache.StoreOptions[T]{},
	)
	if err != nil {
		t.Fatalf("failed to create cache: %s", err)
	}

	t.Cleanup(func() { cache.Close(context.Background()) })

	return cache
}

func newSuite(
	server remotecache.ServerConfig,
	runID string,
	advance func(time.Duration),
) cachetest.Suite {
	withPrefix := func(prefix string) remotecache.ServerConfig {
		result := server
		result.KeyPrefix = runID + prefix

		return result
	}

	return cachetest.Suite{
		NewString: func(t *testing.T, prefix string, ttl goutils.Duration) gocache.Cache[string] {
			conf := withPrefix(prefix)
			conf.TTL = ttl

			return newCache[string](t, conf)
		},
		NewBytes: func(t *testing.T, prefix string) gocache.Cache[[]byte] {
			return newCache[[]byte](t, withPrefix(prefix))
		},
		NewUser: func(t *testing.T, prefix string) gocache.Cache[cachetest.User] {
			return newCache[cachetest.User](t, withPrefix(prefix))
		},
		Advance: advance,
	}
}

func TestValkeyCache_InProcess(t *testing.T) {
	server := miniredis.RunT(t)

	newSuite(serverConfig(server.Addr()), "", server.FastForward).Run(t)
}

// Runs against real servers. Start them with "docker compose up -d --wait" and set TEST_REMOTE_SERVERS=1.
func TestValkeyCache_Integration(t *testing.T) {
	if os.Getenv("TEST_REMOTE_SERVERS") == "" {
		t.Skip("TEST_REMOTE_SERVERS is not set")
	}

	password := goenvconf.NewEnvStringValue("secret")

	standalone := serverConfig("127.0.0.1:17100")
	standalone.Password = &password
	standalone.DB = 1

	cluster := serverConfig("127.0.0.1:17101")
	cluster.Cluster = true

	sentinel := serverConfig("127.0.0.1:17105")
	sentinel.Sentinel = &remotecache.CacheSentinelConfig{MasterName: "primary"}

	// Unlike Redis, Valkey 9 supports numbered databases in the cluster mode.
	clusterDatabase := cluster
	clusterDatabase.DB = 1

	configs := map[string]remotecache.ServerConfig{
		"standalone":       standalone,
		"cluster":          cluster,
		"sentinel":         sentinel,
		"cluster database": clusterDatabase,
	}

	runID := strconv.FormatInt(time.Now().UnixNano(), 36) + "-"

	for name, conf := range configs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			newSuite(conf, runID, time.Sleep).Run(t)
		})
	}
}

// A replica takes over when a primary of the cluster crashes.
func TestValkeyCache_ClusterFailover(t *testing.T) {
	if os.Getenv("TEST_REMOTE_SERVERS") == "" {
		t.Skip("TEST_REMOTE_SERVERS is not set")
	}

	const address = "127.0.0.1:17101"

	cachetest.RunClusterFailover(t, address, func(t *testing.T, prefix string) gocache.Cache[string] {
		conf := serverConfig(address)
		conf.Cluster = true
		conf.KeyPrefix = prefix
		conf.OperationTimeout = goutils.Duration(200 * time.Millisecond)

		return newCache[string](t, conf)
	})
}

func TestNewValkeyCache_Authentication(t *testing.T) {
	server := miniredis.RunT(t)
	server.RequireUserAuth("user", "secret")

	username := goenvconf.NewEnvStringValue("user")
	password := goenvconf.NewEnvStringVariable("CACHE_PASSWORD")

	conf := ValkeyCacheConfig{ServerConfig: serverConfig(server.Addr())}
	conf.Username = &username
	conf.Password = &password

	for value, valid := range map[string]bool{"secret": true, "wrong": false} {
		cache, err := NewValkeyCache(context.Background(), conf, remotecache.StoreOptions[string]{
			GetEnv: func(string) (string, error) { return value, nil },
		})
		if (err == nil) != valid {
			t.Errorf("password %q: got error %v, want valid %t", value, err, valid)
		}

		if cache != nil {
			cache.Close(context.Background())
		}
	}
}

func TestNewValkeyCache_TLS(t *testing.T) {
	serverTLS, caPEM := cachetest.NewCertificate(t)

	server := miniredis.NewMiniRedis()
	if err := server.StartTLS(serverTLS); err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	ca := goenvconf.NewEnvStringValue(caPEM)
	conf := serverConfig(server.Addr())
	conf.TLS = &remotecache.CacheTLSConfig{CAPem: &ca}

	if _, err := newCache[string](t, conf).Set(context.Background(), "a", "1"); err != nil {
		t.Errorf("Set() with TLS: %s", err)
	}

	// The certificate is not signed by a system CA.
	conf.TLS = &remotecache.CacheTLSConfig{}

	_, err := NewValkeyCache(
		context.Background(),
		ValkeyCacheConfig{ServerConfig: conf},
		remotecache.StoreOptions[string]{},
	)
	if err == nil {
		t.Error("expected an error with an untrusted certificate")
	}
}

func TestNewValkeyCache_Unreachable(t *testing.T) {
	server := miniredis.RunT(t)
	conf := serverConfig(server.Addr())
	server.Close()

	_, err := NewValkeyCache(
		context.Background(),
		ValkeyCacheConfig{ServerConfig: conf},
		remotecache.StoreOptions[string]{},
	)
	if err == nil {
		t.Error("expected an error if the server is unreachable")
	}
}

func TestValkeyCache_ServerError(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	cache := newCache[string](t, serverConfig(server.Addr()))

	server.SetError("ERR failure")

	_, getErr := cache.Get(ctx, "a")
	_, setErr := cache.Set(ctx, "a", "1")
	_, deleteErr := cache.Delete(ctx, "a")

	for name, err := range map[string]error{
		"Get": getErr, "Set": setErr, "Delete": deleteErr, "Clear": cache.Clear(ctx),
	} {
		if err == nil || errors.Is(err, gocache.ErrCacheMiss) {
			t.Errorf("%s: got %v, want the server error", name, err)
		}
	}
}

func newLazyCache(t *testing.T, server remotecache.ServerConfig) gocache.Cache[string] {
	t.Helper()

	server.LazyConnect = true

	cache, err := NewValkeyCache(
		context.Background(),
		ValkeyCacheConfig{ServerConfig: server},
		remotecache.StoreOptions[string]{
			Logger: slog.New(slog.DiscardHandler),
		},
	)
	if err != nil {
		t.Fatalf("failed to create cache: %s", err)
	}

	t.Cleanup(func() { cache.Close(context.Background()) })

	return cache
}

// The cache is created while the server is down, connects when it is up, and survives an outage.
func TestValkeyCache_LazyConnect(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	conf := serverConfig(server.Addr())
	server.Close()

	cache := newLazyCache(t, conf)

	// Each connection that was broken by the outage may fail once, so results are not stable immediately.
	waitFor := func(up bool) {
		t.Helper()

		for start := time.Now(); time.Since(start) < 10*time.Second; time.Sleep(20 * time.Millisecond) {
			_, err := cache.Set(ctx, "a", "1")
			healthErr := cache.(gocache.HealthChecker).HealthCheck(ctx)

			if (err == nil) == up && (healthErr == nil) == up {
				return
			}
		}

		t.Fatalf("timeout while waiting for the server, up: %t", up)
	}

	_, err := cache.Get(ctx, "a")
	if err == nil || errors.Is(err, gocache.ErrCacheMiss) {
		t.Fatalf("Get() without the server: got %v, want a connection error", err)
	}

	for range 2 {
		if err := server.Restart(); err != nil {
			t.Fatal(err)
		}

		waitFor(true)

		server.Close()
		waitFor(false)
	}
}

// The server accepts connections but never replies.
func TestValkeyCache_OperationTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	conf := serverConfig(listener.Addr().String())
	conf.OperationTimeout = goutils.Duration(100 * time.Millisecond)
	cache := newLazyCache(t, conf)

	for name, call := range map[string]func(context.Context) error{
		"Get":    func(ctx context.Context) error { _, err := cache.Get(ctx, "a"); return err },
		"Set":    func(ctx context.Context) error { _, err := cache.Set(ctx, "a", "1"); return err },
		"Delete": func(ctx context.Context) error { _, err := cache.Delete(ctx, "a"); return err },
	} {
		start := time.Now()
		if err := call(context.Background()); err == nil {
			t.Errorf("%s: expected an error", name)
		}

		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("%s: took %s", name, elapsed)
		}
	}
}

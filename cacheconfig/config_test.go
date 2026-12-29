package cacheconfig

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hasura/goenvconf"
	"github.com/pb33f/go-yaml"
	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/memorycache"
	"github.com/relychan/gocache/cache/rediscache"
	"github.com/relychan/gocache/cache/remotecache"
	"github.com/relychan/gocache/cache/valkeycache"
	"github.com/relychan/gocache/cachemanager"
	"github.com/relychan/goutils"
)

func testConfigs() map[string]struct {
	json, yaml string
	want       gocache.CacheConfig
} {
	password := goenvconf.NewEnvStringVariable("PASSWORD")
	serverName := goenvconf.NewEnvStringValue("example.com")
	server := remotecache.ServerConfig{
		Addresses: goenvconf.NewEnvStringSliceValue([]string{"a:1"}),
		Password:  &password,
		DB:        2,
		Sentinel:  &remotecache.CacheSentinelConfig{MasterName: "primary"},
		TLS:       &remotecache.CacheTLSConfig{ServerName: &serverName},
		KeyPrefix: "users",
		TTL:       goutils.Duration(5 * time.Minute),
	}
	serverJSON := `"addresses":{"value":["a:1"]},"password":{"env":"PASSWORD"},"db":2,"sentinel":{"masterName":"primary"},` +
		`"tls":{"serverName":{"value":"example.com"}},"keyPrefix":"users","ttl":"5m"`
	serverYAML := `
addresses:
  value: ["a:1"]
password:
  env: PASSWORD
db: 2
sentinel:
  masterName: primary
tls:
  serverName:
    value: example.com
keyPrefix: users
ttl: 5m
`

	return map[string]struct {
		json, yaml string
		want       gocache.CacheConfig
	}{
		"memory": {
			`{"type":"memory","capacity":5,"ttl":"1m"}`,
			"type: memory\ncapacity: 5\nttl: 1m",
			&memorycache.MemoryCacheConfig{
				CacheOptions: gocache.CacheOptions{Capacity: 5, TTL: goutils.Duration(time.Minute)},
			},
		},
		"redis": {
			`{"type":"redis","poolSize":3,"readTimeout":"3s",` + serverJSON + `}`,
			"type: redis\npoolSize: 3\nreadTimeout: 3s" + serverYAML,
			&rediscache.RedisCacheConfig{
				ServerConfig: server,
				RedisPoolConfig: rediscache.RedisPoolConfig{
					PoolSize:    3,
					ReadTimeout: goutils.Duration(3 * time.Second),
				},
			},
		},
		"valkey": {
			`{"type":"valkey","pipelineMultiplex":3,` + serverJSON + `}`,
			"type: valkey\npipelineMultiplex: 3" + serverYAML,
			&valkeycache.ValkeyCacheConfig{
				ServerConfig:           server,
				ValkeyConnectionConfig: valkeycache.ValkeyConnectionConfig{PipelineMultiplex: 3},
			},
		},
	}
}

func TestCacheConfig_Encoding(t *testing.T) {
	type codec struct {
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}

	jsonCodec := codec{json.Marshal, json.Unmarshal}
	yamlCodec := codec{
		func(v any) ([]byte, error) { return yaml.Marshal(v) },
		func(b []byte, v any) error { return yaml.Unmarshal(b, v) },
	}

	for name, tc := range testConfigs() {
		want := NewCacheConfig(tc.want)

		for format, run := range map[string]struct {
			codec codec
			input string
		}{"json": {jsonCodec, tc.json}, "yaml": {yamlCodec, tc.yaml}} {
			t.Run(name+"/"+format, func(t *testing.T) {
				var got CacheConfig
				if err := run.codec.unmarshal([]byte(run.input), &got); err != nil {
					t.Fatal(err)
				}

				if !got.Equal(want) {
					t.Errorf("decoded: got %+v, want %+v", got.Interface(), tc.want)
				}

				if err := got.Validate(); err != nil {
					t.Errorf("Validate(): %s", err)
				}

				output, err := run.codec.marshal(got)
				if err != nil {
					t.Fatal(err)
				}

				var decoded CacheConfig
				if err := run.codec.unmarshal(output, &decoded); err != nil {
					t.Fatalf("failed to decode the output: %s\n%s", err, output)
				}

				if !decoded.Equal(want) {
					t.Errorf("round trip: got %s", output)
				}
			})
		}
	}
}

func TestCacheConfig_InvalidType(t *testing.T) {
	for input, want := range map[string]error{
		`{}`:                  ErrCacheTypeRequired,
		`{"type":""}`:         ErrCacheTypeRequired,
		`{"type":"memcache"}`: ErrUnsupportedCacheType,
	} {
		var config CacheConfig
		if err := json.Unmarshal([]byte(input), &config); !errors.Is(err, want) {
			t.Errorf("json %s: got %v, want %v", input, err, want)
		}

		// JSON is also valid YAML.
		if err := yaml.Unmarshal([]byte(input), &config); !errors.Is(err, want) {
			t.Errorf("yaml %s: got %v, want %v", input, err, want)
		}
	}

	if _, err := NewCacheFromConfig(
		context.Background(),
		CacheConfig{},
		Options[string]{},
	); !errors.Is(
		err,
		ErrCacheTypeRequired,
	) {
		t.Errorf("empty config: got %v, want ErrCacheTypeRequired", err)
	}
}

func TestCacheConfig_ClusterDatabase(t *testing.T) {
	server := remotecache.ServerConfig{
		Addresses: goenvconf.NewEnvStringSliceValue(
			[]string{"a:1"},
		),
		Cluster:   true,
		DB:        1,
		KeyPrefix: "a",
	}

	if err := (rediscache.RedisCacheConfig{ServerConfig: server}).Validate(); err == nil {
		t.Error("redis: expected an error with a database in the cluster mode")
	}

	if err := (valkeycache.ValkeyCacheConfig{ServerConfig: server}).Validate(); err != nil {
		t.Errorf("valkey: %s", err)
	}
}

func TestNewCacheFromConfig(t *testing.T) {
	ctx := context.Background()
	address := miniredis.RunT(t).Addr()

	for name, input := range map[gocache.CacheType]string{
		"memory": `{"type":"memory"}`,
		"redis":  `{"type":"redis","addresses":{"value":["` + address + `"]},"keyPrefix":"r"}`,
		"valkey": `{"type":"valkey","addresses":{"value":["` + address + `"]},"keyPrefix":"v"}`,
	} {
		var config CacheConfig
		if err := json.Unmarshal([]byte(input), &config); err != nil {
			t.Fatal(err)
		}

		cache, err := NewCacheFromConfig(ctx, config, Options[string]{})
		if err != nil {
			t.Fatalf("%s: %s", name, err)
		}
		defer cache.Close(ctx)

		if inserted, err := cache.Set(
			ctx,
			"a",
			"1",
		); cache.Type() != name || !inserted ||
			err != nil {
			t.Errorf("%s: got type %s, inserted %t, error %v", name, cache.Type(), inserted, err)
		}
	}
}

func TestCacheManagerConfig_Encoding(t *testing.T) {
	want := CacheManagerConfig{
		Stores: []CacheConfig{
			NewCacheConfig(&rediscache.RedisCacheConfig{ServerConfig: remotecache.ServerConfig{
				Addresses:        goenvconf.NewEnvStringSliceValue([]string{"a:1"}),
				KeyPrefix:        "users",
				OperationTimeout: goutils.Duration(200 * time.Millisecond),
				LazyConnect:      true,
			}}),
			NewCacheConfig(&memorycache.MemoryCacheConfig{CacheOptions: gocache.CacheOptions{Capacity: 5}}),
		},
		HealthCheck: cachemanager.CacheHealthCheckConfig{Interval: goutils.Duration(10 * time.Second)},
	}
	unmarshalYAML := func(b []byte, v any) error { return yaml.Unmarshal(b, v) }

	check := func(name string, input []byte, unmarshal func([]byte, any) error) {
		t.Helper()

		var got CacheManagerConfig
		if err := unmarshal(input, &got); err != nil {
			t.Fatalf("%s: %s", name, err)
		}

		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v from %s", name, got, input)
		}
	}

	check("json", []byte(`{"stores":[{"type":"redis","addresses":{"value":["a:1"]},"keyPrefix":"users",`+
		`"operationTimeout":"200ms","lazyConnect":true},{"type":"memory","capacity":5}],"healthCheck":{"interval":"10s"}}`), json.Unmarshal)
	check("yaml", []byte(`
stores:
  - type: redis
    addresses:
      value: ["a:1"]
    keyPrefix: users
    operationTimeout: 200ms
    lazyConnect: true
  - type: memory
    capacity: 5
healthCheck:
  interval: 10s
`), unmarshalYAML)

	jsonOutput, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}

	check("json round trip", jsonOutput, json.Unmarshal)

	yamlOutput, err := yaml.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}

	check("yaml round trip", yamlOutput, unmarshalYAML)
}

func TestCacheManagerConfig_Validate(t *testing.T) {
	for input, want := range map[string]error{
		`{}`: cachemanager.ErrStoreRequired,
		`{"stores":[{"type":"memory"},{"type":"redis","keyPrefix":"a"}]}`: remotecache.ErrAddressRequired,
	} {
		var config CacheManagerConfig
		if err := json.Unmarshal([]byte(input), &config); err != nil {
			t.Fatal(err)
		}

		if _, err := NewCacheManagerFromConfig(context.Background(), config, Options[string]{}); !errors.Is(err, want) {
			t.Errorf("%s: got %v, want %v", input, err, want)
		}
	}
}

// The service starts while Redis and Valkey are down, uses the memory store, and switches when Redis is up.
func TestNewCacheManagerFromConfig_Failover(t *testing.T) {
	ctx := context.Background()
	redisServer, valkeyServer := miniredis.RunT(t), miniredis.RunT(t)
	redisAddress, valkeyAddress := redisServer.Addr(), valkeyServer.Addr()

	redisServer.Close()
	valkeyServer.Close()

	var config CacheManagerConfig

	err := json.Unmarshal([]byte(`{"healthCheck":{"interval":"20ms"},"stores":[
		{"type":"redis","addresses":{"value":["`+redisAddress+`"]},"keyPrefix":"a","operationTimeout":"300ms"},
		{"type":"valkey","addresses":{"value":["`+valkeyAddress+`"]},"keyPrefix":"a","operationTimeout":"300ms"},
		{"type":"memory"}]}`), &config)
	if err != nil {
		t.Fatal(err)
	}

	cache, err := NewCacheManagerFromConfig(
		ctx,
		config,
		Options[string]{Logger: slog.New(slog.DiscardHandler)},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close(ctx)

	waitActive := func(want gocache.CacheType) {
		t.Helper()

		for start := time.Now(); time.Since(start) < 10*time.Second; time.Sleep(10 * time.Millisecond) {
			for _, status := range cache.(*cachemanager.CacheManager[string]).Status() {
				if status.Active && status.Type == want {
					return
				}
			}
		}

		t.Fatalf("timeout while waiting for the %s store", want)
	}

	check := func(value string) {
		t.Helper()

		if _, err := cache.Set(ctx, "k", value); err != nil {
			t.Fatal(err)
		}

		if got, err := cache.Get(ctx, "k"); err != nil || got != value {
			t.Fatalf("got (%q, %v), want %q", got, err, value)
		}
	}

	waitActive("memory")
	check("1")

	if err := valkeyServer.Restart(); err != nil {
		t.Fatal(err)
	}

	waitActive("valkey")
	check("2")

	if err := redisServer.Restart(); err != nil {
		t.Fatal(err)
	}

	waitActive("redis")
	check("3")

	redisServer.Close()
	check("4")
	waitActive("valkey")
	check("5")
}

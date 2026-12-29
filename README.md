# gocache

gocache provides a generic cache interface for Go, with in-memory, Redis and Valkey stores and an OpenTelemetry wrapper.

| Package             | Description                                                                             |
| ------------------- | --------------------------------------------------------------------------------------- |
| `gocache`           | The `Cache[T]` interface, common options and `ErrCacheMiss`                             |
| `cache/memorycache` | In-memory store backed by [otter](https://github.com/maypok86/otter)                    |
| `cache/rediscache`  | Redis store backed by [go-redis](https://github.com/redis/go-redis)                     |
| `cache/valkeycache` | Valkey store backed by [valkey-go](https://github.com/valkey-io/valkey-go)              |
| `cachemanager`      | Falls back to other stores while the preferred store is unavailable                     |
| `cacheconfig`       | Creates any store from a JSON or YAML config                                            |
| `cache/remotecache` | Connection options and value codecs shared by the Redis and Valkey stores               |
| `cache/cloudauth`   | IAM and token authentication for managed services of AWS, Google Cloud and Azure        |
| `telemetrycache`    | Wrapper that adds traces and metrics to any `Cache[T]`                                  |

## Installation

```bash
go get github.com/relychan/gocache
```

## Usage

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"time"

	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/memorycache"
	"github.com/relychan/goutils"
)

func main() {
	ctx := context.Background()

	cache, err := memorycache.NewMemoryCache[string](gocache.CacheOptions{
		Capacity: 1000,
		TTL:      goutils.Duration(5 * time.Minute),
	}, slog.Default())
	if err != nil {
		log.Fatal(err)
	}
	defer cache.Close(ctx)

	if _, err := cache.Set(ctx, "greeting", "hello"); err != nil {
		log.Fatal(err)
	}

	value, err := cache.Get(ctx, "greeting")

	switch {
	case err == nil:
		fmt.Println(value)
	case errors.Is(err, gocache.ErrCacheMiss):
		fmt.Println("not cached")
	default:
		log.Fatal(err)
	}
}
```

### Behavior

- `Get` returns `ErrCacheMiss` if the key is absent or expired.
- `Set` returns `true` if the key is new and `false` if it replaced an existing value.
- `Delete` returns `true` if the key was present.
- `Set` with `gocache.WithTTL(ttl)` overrides the TTL of the store for one item. The item does not expire if it is 0 or less.
- `Delete` with `gocache.WithPrefix()` removes every key that starts with the given key, and returns `true` if there was any. It scans the whole store, so do not use it on hot paths.
- Values in the memory store are not copied. If `T` is a slice, map or pointer, do not modify a value after `Set` or `Get`.

### Memory options

`CacheOptions` can be loaded from JSON or YAML.

| Field      | Default      | Description                                                                                   |
| ---------- | ------------ | --------------------------------------------------------------------------------------------- |
| `capacity` | `10000`      | Maximum number of entries                                                                     |
| `ttl`      | No expiry    | Time-to-live, such as `5m` or `1h`. `Set` restarts it, including on overwrite; `Get` does not |

## Redis and Valkey

Use `rediscache` for Redis 6.2 or later and `valkeycache` for Valkey. They are separate stores because the servers have diverged and go-redis officially supports Redis only.

`cacheconfig.CacheConfig` decodes the config of any store from JSON or YAML. The `type` field is `memory`, `redis` or `valkey`.

```yaml
type: valkey
addresses:
  value: ["localhost:6379"]
password:
  env: CACHE_PASSWORD
keyPrefix: users
ttl: 5m
tls:
  caFile:
    value: /etc/certs/ca.pem
```

```go
var config cacheconfig.CacheConfig
if err := yaml.Unmarshal(data, &config); err != nil { // github.com/pb33f/go-yaml
	log.Fatal(err)
}

cache, err := cacheconfig.NewCacheFromConfig(ctx, config, cacheconfig.Options[User]{})
```

To avoid importing every client, create a single store with `rediscache.NewRedisCache` or `valkeycache.NewValkeyCache`.

- The constructor returns an error if the server is unreachable. Enable `lazyConnect` to start anyway and connect later.
- If the server fails later, operations return an error other than `ErrCacheMiss` within `operationTimeout`, and work again when the server is back. Treat any `Get` error as a miss, or use the [cache manager](#cache-manager).
- Keys are stored as `<keyPrefix>:<key>`. `Clear` removes every key with the prefix and nothing else, so caches that share a database need different prefixes.
- `string` and `[]byte` values are stored as they are, and other types in JSON. Set `Codec` in the options to change the encoding.
- `Close` closes connections. Values remain in the server.
- There is no `capacity` option. Limit memory with `maxmemory` and an eviction policy on the server.

### Common options

`addresses`, credentials and TLS fields accept `{value: ...}`, `{env: NAME}`, or both, where `value` is the default.

| Field         | Default      | Description                                                                                          |
| ------------- | ------------ | ---------------------------------------------------------------------------------------------------- |
| `addresses`   | Required     | `host:port` of the server, cluster nodes or sentinels. Multiple addresses without `sentinel` mean a cluster |
| `keyPrefix`   | Required     | Prefix of all keys                                                                                   |
| `ttl`         | No expiry    | Time-to-live from the last write                                                                     |
| `username`, `password` |     | Credentials of the server                                                                            |
| `auth`        |              | [Token authentication](#cloud-authentication) of a cloud provider, instead of `password`             |
| `db`          | `0`          | Database index. In the cluster mode, it requires Valkey 9 with `cluster-databases` configured        |
| `cluster`     | `false`      | Enables the cluster mode with a single address                                                       |
| `sentinel`    |              | `masterName`, and optional `username` and `password` of sentinels                                    |
| `tls`         | Disabled     | Enabled if present: `caFile`, `certFile`, `keyFile`, or `caPem`, `certPem`, `keyPem` in base64; `serverName`, `insecureSkipVerify` |
| `clientName`  |              | Connection name shown on the server                                                                  |
| `dialTimeout` | `5s`         | Timeout for new connections                                                                          |

| `operationTimeout` | `1s`    | Timeout for each `Get`, `Set` and `Delete`, including retries. `Clear` and `Delete` with a prefix are limited by the context only |
| `lazyConnect` | `false`      | Logs a warning instead of failing if the server is unreachable at startup                            |

After a failover in a cluster, calls for the affected keys return errors until a replica is promoted and the client finds it. This usually takes a few seconds more than the `cluster-node-timeout` of the servers. Reads always use primaries.

### Cloud authentication

Managed services accept either a password or short-lived tokens. For access keys, AUTH strings and passwords of RBAC users, set `username` and `password`. For tokens, set one provider in `auth`:

| `auth`  | Services                                                         | `username`                                      | `tls`       | Credentials                    |
| ------- | ---------------------------------------------------------------- | ----------------------------------------------- | ----------- | ------------------------------ |
| `aws`   | ElastiCache (Valkey 7.2+, Redis OSS 7.0+), MemoryDB (7.0+)       | Required. The user ID must equal the user name  | Required    | Default chain of the AWS SDK   |
| `gcp`   | Memorystore for Valkey, Memorystore for Redis Cluster            | `default`, or the email of the principal        | Recommended | Application Default Credentials |
| `azure` | Azure Managed Redis, Azure Cache for Redis (Basic to Premium)    | Object ID of the identity, read from the token  | Required    | `DefaultAzureCredential`, or a managed identity |

Memorystore for Redis (not Cluster) only documents the AUTH string, which is set in `password`.

```yaml
type: valkey
addresses:
  value: ["my-cache-abc123.serverless.use1.cache.amazonaws.com:6379"]
username:
  value: app-user
auth:
  aws:
    cacheName:
      value: my-cache
    serverless: true
cluster: true
tls: {}
keyPrefix: users
```

| Field                           | Default       | Description                                                                        |
| ------------------------------- | ------------- | ---------------------------------------------------------------------------------- |
| `aws.cacheName`                 | Required      | Replication group ID, serverless cache name or MemoryDB cluster name, not the endpoint |
| `aws.service`                   | `elasticache` | `elasticache` or `memorydb`                                                        |
| `aws.region`                    | From the environment | Region of the cache                                                         |
| `aws.serverless`                | `false`       | Must be `true` for ElastiCache Serverless only                                     |
| `azure.managedIdentityClientId` |               | Client ID of a user-assigned managed identity                                      |

`gcp` has no options: write `gcp: {}`. In-transit encryption of Memorystore uses its own CA, so set `tls.caFile`.

- The identity needs `elasticache:Connect` or `memorydb:connect` on AWS, `roles/memorystore.dbConnectionUser` or `roles/redis.dbConnectionUser` on Google Cloud, or to be added as a Redis user on Azure.
- Tokens are renewed in the background before they expire, and open connections are authenticated again. If renewal fails, the current token is used until it expires.
- `auth` does not support `sentinel`.

`cacheconfig` creates the provider from the config. With `rediscache` or `valkeycache`, create it yourself so that cloud SDKs are compiled only if you need them:

```go
provider, err := cloudauth.NewCredentialsProvider(ctx, config.ServerConfig, nil)
if err != nil {
	log.Fatal(err)
}

cache, err := valkeycache.NewValkeyCache(ctx, config, remotecache.StoreOptions[User]{CredentialsProvider: provider})
```

For other sources, such as a secret manager that rotates passwords, implement `remotecache.CredentialsProvider`. It is used by stores that have neither `auth` nor `password` in the config.

### Redis options

Defaults come from go-redis: `readTimeout`, `writeTimeout`, `maxRetries`, `poolSize`, `poolTimeout`, `minIdleConns`, `maxIdleConns`, `maxActiveConns`, `connMaxIdleTime`, `connMaxLifetime`.

### Valkey options

Defaults come from valkey-go, which shares a few connections instead of using a pool: `connWriteTimeout`, `connLifetime`, `pipelineMultiplex` (2^n connections per node, up to 8).

## Cache manager

The manager sends operations to the first healthy store in the list, and switches back when a preferred store recovers.

```yaml
stores:
  - type: redis
    addresses:
      value: ["localhost:6379"]
    keyPrefix: users
    ttl: 5m
    operationTimeout: 200ms
  - type: memory
    capacity: 10000
    ttl: 1m
healthCheck:
  interval: 5s
```

```go
var config cacheconfig.CacheManagerConfig
if err := yaml.Unmarshal(data, &config); err != nil {
	log.Fatal(err)
}

cache, err := cacheconfig.NewCacheManagerFromConfig(ctx, config, cacheconfig.Options[User]{})
```

To use custom stores, pass any list of `Cache[T]` to `cachemanager.NewCacheManager`. The manager owns the stores and closes them.

- **Fallback**: if an operation fails, the same call is retried on the next store. A miss is a valid result and does not reach the next store. The manager is not a multi-level cache.
- **Unhealthy**: a store is skipped after `failureThreshold` consecutive failed operations, or one failed health check. If every store fails, operations return `ErrNoAvailableStore`.
- **Recovery**: the store is used again after `successThreshold` consecutive successful health checks. Keys that were written or deleted during the outage are removed from it first, so it does not return stale values. If there are more than 10,000 such keys, the whole store is cleared.
- **Deleting a prefix** applies to all stores. A store that is unavailable at that time is cleared entirely before it is used again.
- **Fallback stores are cleared** after a preferred store recovers.
- **Monitoring**: the manager records [metrics and spans of every store](#cache-manager-telemetry).
- **Startup**: remote stores in the config always use `lazyConnect`.
- **Timeouts**: if the context of the caller expires, there is no time left for the next store. Use an `operationTimeout` shorter than the deadline of callers.

Each process tracks health and stale keys by itself. If one instance fails over while others still use Redis, they can see different values, and stale keys are forgotten if the process restarts during an outage. Set a `ttl` to limit how long that lasts.

| `healthCheck` field | Default | Description                                                |
| ------------------- | ------- | ---------------------------------------------------------- |
| `interval`          | `5s`    | Interval between health checks of each store               |
| `timeout`           | `1s`    | Timeout of each health check                               |
| `failureThreshold`  | `3`     | Consecutive failed operations that make a store unhealthy  |
| `successThreshold`  | `2`     | Consecutive successful checks that make a store healthy    |

Custom stores can implement `gocache.HealthChecker`. Stores without it are assumed to pass health checks. `CacheManager.Status` returns the health of every store, and `Type` returns the type of the active store, so `cache.system.name` in traces shows which store served the call or was tried first.

## JSON schema

[jsonschema/gocache.schema.json](jsonschema/gocache.schema.json) describes `CacheConfig` and `CacheManagerConfig`, including comments of all fields. Editors can use it to validate and complete config files:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/relychan/gocache/refs/heads/main/jsonschema/gocache.schema.json
type: redis
```

Projects that embed these configs in their own schema can copy its `$defs` and refer to `#/$defs/CacheConfig`, `#/$defs/CacheManagerConfig` or `#/$defs/CacheOptions`.

## Observability

Wrap any cache to record traces and metrics:

```go
cache, err = telemetrycache.NewTelemetryCache(cache, otel.Meter("my-service"), "myapp")
```

The last required argument is a prefix for metric names, for example `myapp.rely_cache.get_total`. It can be empty.

| Option               | Description                                                                                               |
| -------------------- | --------------------------------------------------------------------------------------------------------- |
| `WithTracerProvider` | Sets the tracer provider. The global provider is used by default                                          |
| `WithKeyAttribute`   | Records the raw key in the `cache.key` span attribute. Off by default because keys may be sensitive       |

### Metrics

> [!NOTE]
> Prometheus may replace dots in the metric name with underscores and add a unit suffix.

| Metric                    | Type      | `status` values         | Description                    |
| ------------------------- | --------- | ----------------------- | ------------------------------ |
| `rely_cache.get_total`         | Counter   | `hit`, `miss`, `error`  | Number of `Get` calls          |
| `rely_cache.get_total_time`    | Histogram | `hit`, `miss`, `error`  | Duration of `Get`, in seconds  |
| `rely_cache.set_total_time`    | Histogram | `success`, `error`      | Duration of `Set`, in seconds  |
| `rely_cache.delete_total_time` | Histogram | `success`, `error`      | Duration of `Delete`, in seconds |
| `rely_cache.clear_total_time`  | Histogram | `success`, `error`      | Duration of `Clear`, in seconds |

### Traces

`Get`, `Set`, `Delete` and `Clear` create the spans `GetCache`, `SetCache`, `DeleteCache` and `ClearCache`.

| Attribute           | Spans           | Description                                                 |
| ------------------- | --------------- | ----------------------------------------------------------- |
| `cache.system.name` | All             | Type of the wrapped store, such as `memory`                 |
| `cache.hit`         | `GetCache`      | Whether the key was found. Not set on errors                |
| `cache.exist`       | `SetCache`, `DeleteCache` | Whether the key existed before the call. Not set on errors |
| `cache.key`         | All but `ClearCache` | The raw key. Only with `WithKeyAttribute`              |

### Cache manager telemetry

The manager monitors each store by itself, so its stores do not need `NewTelemetryCache`. It uses the global OpenTelemetry providers, or the ones in the options:

```go
cache, err := cacheconfig.NewCacheManagerFromConfig(
	ctx, config, cacheconfig.Options[User]{},
	cachemanager.WithMeter(otel.Meter("my-service"), "myapp"),
	cachemanager.WithTracerProvider(provider),
)
```

Wrap the manager with `NewTelemetryCache` as well to measure whole calls, including fallbacks. Managers that share a meter need different prefixes.

| Metric                            | Type      | Description                                                                              |
| --------------------------------- | --------- | ---------------------------------------------------------------------------------------- |
| `rely_cache.store.operation_time`      | Histogram | Duration of each attempt on a store, in seconds. Its count is the number of attempts     |
| `rely_cache.store.health_check_time`   | Histogram | Duration of health checks, in seconds. `status` is `success` or `error`                  |
| `rely_cache.store.health_change_total` | Counter   | Health changes. `status` is `healthy` or `unhealthy`                                     |
| `rely_cache.store.healthy`             | Gauge     | `1` if the store is healthy, otherwise `0`                                               |
| `rely_cache.store.active`              | Gauge     | `1` if the store is serving requests, otherwise `0`                                      |
| `rely_cache.store.stale_keys`          | Gauge     | Keys to be removed from the store before it is used again. `10000` means the whole store |

All metrics have the attributes `cache.system.name` and `cache.store.index`, the position in the list from 0. `rely_cache.store.operation_time` also has:

- `cache.operation`: `get`, `set`, `delete` or `clear`.
- `status`: `hit`, `miss`, `success`, `error`, `canceled` if the context of the caller is done, or `invalid_value` if the value can not be encoded or decoded.

Useful alerts are `rely_cache.store.healthy == 0`, `rely_cache.store.active == 1` with an index greater than 0, and a rising `rely_cache.store.health_change_total`, which means that a store is flapping.

Each attempt creates a `GetCacheStore`, `SetCacheStore`, `DeleteCacheStore` or `ClearCacheStore` span, so a fallback is visible as consecutive spans in one trace. Health checks create a `CheckCacheStore` span only if the health changes. Keys are never recorded.

## Development

```bash
go test -race ./...
golangci-lint run

# Update the JSON schema after changing configs
(cd jsonschema && go generate ./... && go test ./...)

# Integration tests with real Redis and Valkey servers
docker compose up -d --wait
TEST_REMOTE_SERVERS=1 go test -race ./...
docker compose down
```

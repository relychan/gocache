# AGENTS.md

Guidance for AI coding agents working in this repository.

## Project Overview

`github.com/relychan/gocache` is a small Go library that defines a generic cache interface for the RelyChan ecosystem, in-memory, Redis and Valkey implementations, and an OpenTelemetry decorator. It is a library only; there is no binary.

- **Go version**: see `go.mod`
- **Main dependencies**: `maypok86/otter/v2` (in-memory store), `redis/go-redis/v9`, `valkey-io/valkey-go`, `hasura/goenvconf` (config values from environment variables), `relychan/goutils` (`Duration` config type), AWS and Azure SDKs and `golang.org/x/oauth2` (`cloudauth` only), `go.opentelemetry.io/otel` (library code uses the API packages only; the SDK is for tests)

## Repository Structure

```
gocache/
├── cache.go              # Cache[T] and CacheConfig interfaces, ErrCacheMiss, CacheType, CacheOptions
├── options.go            # SetOption (WithTTL) and DeleteOption (WithPrefix), resolved by stores
├── cache/                # Stores and the packages that they share. It does not contain Go files itself
│   ├── memorycache/      # MemoryCache[T]: otter-backed store, slog adapter for otter
│   ├── rediscache/       # RedisCache[T]: go-redis store
│   ├── valkeycache/      # ValkeyCache[T]: valkey-go store
│   ├── remotecache/      # Shared by remote stores: ServerConfig, CacheTLSConfig, Codec[T], Keyspace, CredentialsCache
│   └── cloudauth/        # CredentialsProvider of AWS, Google Cloud and Azure, the only package that imports cloud SDKs
├── cachemanager/         # CacheManager[T]: fallback, health checks, removal of stale keys, spans and metrics of each store
├── cacheconfig/          # CacheConfig: decodes any store config by its type field; CacheManagerConfig; constructors from configs
├── telemetrycache/
│   ├── cache.go          # TelemetryCache[T]: decorator adding spans and metrics
│   └── metrics.go        # Metric instruments and status attributes
├── jsonschema/           # Separate module: generator and gocache.schema.json, which is used by other projects
├── internal/cachetest/   # Conformance suite for remote stores
└── testdata/             # Start script of the integration test servers in compose.yaml
```

`gocache` must not import its subpackages. `memorycache`, `remotecache`, `cachemanager` and `telemetrycache` depend only on `gocache`. `rediscache` and `valkeycache` may also use `remotecache`, but not each other. `cloudauth` depends on `remotecache`, and stores must not import it, so that they do not pull in cloud SDKs. Only `cacheconfig` imports all stores and `cloudauth`.

## Common Commands

```bash
gofmt -d -s .        # must produce no output
go vet ./...
golangci-lint run    # config in .golangci.yml (v2, nearly all linters enabled)
go test -race ./...
go mod tidy -diff    # must produce no output

# Integration tests against real servers. They are skipped without the variable.
docker compose up -d --wait
TEST_REMOTE_SERVERS=1 go test -race ./...  # failover tests crash a cluster node, which restarts after 15 seconds
docker compose down
```

CI (`.github/workflows/test.yaml`) runs all of these on pull requests and pushes to `main`. Run them before finishing a change. Fix lint issues rather than suppressing them.

After changing a config struct or its comments, run `go generate ./...` in `jsonschema/` and commit `gocache.schema.json`. Tests in that module fail if the file is outdated, or if a field does not have a comment.

- The schema is a separate module, so root commands such as `go test ./...` do not cover it.
- Other projects merge its definitions by name. Give config types specific names, such as `CacheTLSConfig`, because gohttpc already defines `TLSConfig`.

Keep `README.md` in sync when changing options, defaults, metrics or span attributes.

## Behavior to Preserve or Know About

- **Misses are errors.** `Get` returns `ErrCacheMiss` when the key is absent or expired. Callers and `TelemetryCache` detect it with `errors.Is`, so new stores must return it, wrapped or not, and must not return `nil` with a zero value.
- **The `bool` from `Set`**: `true` means the key was newly inserted, `false` means an existing value was replaced. The `bool` from `Delete` means the key was present.
- **TTL runs from the last write.** `MemoryCache` uses `otter.ExpiryWritingFunc`: overwriting a key restarts its TTL, reading it does not. A TTL of 0 or less disables expiry. `WithTTL` overrides the TTL of the store for one `Set` only; `MemoryCache` keeps it next to the value so both are written atomically.
- **`Delete` with `WithPrefix`** scans keys like `Clear`. In remote stores, escape glob characters with `Keyspace.PrefixPattern`. `CacheManager` applies it to every store, and marks all keys stale in stores that miss it, because the journal records single keys only.
- **Capacity** counts entries, not bytes. 0 or less falls back to 10,000.
- **Values are not copied.** For reference types such as `[]byte`, the caller and the cache share memory; do not mutate a value after `Set` or `Get`.
- `NewMemoryCache` falls back to `slog.Default()` when the logger is nil. `MemoryCache.Close` stops otter's cleanup goroutine, discards all entries and may be called more than once.
- **Remote stores** (`rediscache`, `valkeycache`) must behave the same; `internal/cachetest` checks both.
  - `Set` uses `SET ... GET` to know atomically whether the key existed, which requires Redis 6.2 or later.
  - `Clear` scans and unlinks keys under `keyPrefix` on every node. Never replace it with `FLUSHDB`; the database may be shared.
  - Keys are stored as `<keyPrefix>:<key>`. `[]byte` and `string` values are stored as they are, other types in JSON. Changing either format invalidates existing data.
  - `Close` closes connections only; values remain in the server.
  - `operationTimeout` bounds `Get`, `Set` and `Delete` of a single key. It is required: valkey-go retries reads until the context is done.
  - go-redis refreshes the cluster topology only after it gives up dialing, which takes longer than a short `operationTimeout`. `RedisCache.handleError` must refresh it on connection errors, otherwise the store never finds the new primary after a failover.
  - valkey-go can not create a client without a reachable server, so `cache/valkeycache/connector.go` creates it on demand.
  - Wrap codec errors with `gocache.ErrInvalidValue`; `CacheManager` must not treat them as store failures.
- **Dynamic credentials** come from `remotecache.CredentialsProvider` through `CredentialsCache`, which both stores use.
  - Open connections must authenticate again before `ExpiresAt`. AWS closes them after 12 hours, and Azure when the token expires. go-redis is notified by `credentialsStream`; valkey-go calls `AuthCredentialsFn` at `RefreshAfter` and closes the connection if it returns an error, so return credentials that are still valid instead of an error.
  - Never combine a provider with sentinel, because valkey-go sends the same credentials to sentinels.
  - ElastiCache rejects tokens with `ResourceType` for caches that are not serverless.
- **`CacheManager`** is not a store type: it has no `CacheType` constant and `Type` returns the type of the active store. It must not return stale values after a failover. A store that misses a write records the key in its journal, and the key is skipped by reads and deleted from the store before it is healthy. Fallback stores are cleared when a preferred store is active again.
- Stores that depend on a server implement `gocache.HealthChecker`. Decorators must forward it.
- `TelemetryCache` uses the global tracer provider unless `WithTracerProvider` is given. Keys may be sensitive, so they are written to the `cache.key` span attribute only with `WithKeyAttribute`. Never put keys in metric attributes; that would be unbounded cardinality.
- The span attribute `cache.exist` means the key existed before the operation, so for `Set` it is the negation of the returned `bool`.
- Metric names (`[prefix.]rely_cache.get_total`, `rely_cache.get_total_time`, `rely_cache.set_total_time`, `rely_cache.delete_total_time`, `rely_cache.clear_total_time`) and the `status` values (`hit`, `miss`, `success`, `error`) and those of the manager in `cachemanager/telemetry.go` (`[prefix.]rely_cache.store.*`) are externally visible. Treat renaming them as a breaking change.

## Conventions

- All exported identifiers have doc comments.
- Constructors return `(gocache.Cache[T], error)`. Each implementation has a compile-time assertion such as `var _ gocache.Cache[[]byte] = (*MemoryCache[[]byte])(nil)`.
- To add a store, create `cache/<name>cache/`, define a `CacheType` constant, and implement every `Cache[T]` method. Add a config type that implements `gocache.CacheConfig` and register it in `cacheconfig`. It must be safe for concurrent use.
- When the `Cache[T]` interface changes, update `TelemetryCache` too. In the decorator, always delegate to `c.cache`, never to `c`.
- Add tests next to the code. For decorator changes, test every method through a wrapped store, including `Close`. Use `testing/synctest` for expiry tests instead of real sleeps.

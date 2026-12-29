# AGENTS.md

Guidance for AI coding agents working in this repository.

## Project Overview

`github.com/relychan/rely-cache` is a small Go library that defines a generic cache interface for the RelyChan ecosystem, an in-memory implementation, and an OpenTelemetry decorator. It is a library only; there is no binary.

- **Go version**: see `go.mod`
- **Main dependencies**: `maypok86/otter/v2` (in-memory store), `relychan/goutils` (`Duration` config type), `go.opentelemetry.io/otel` (library code uses the API packages only; the SDK is for tests)

## Repository Structure

```
gocache/
├── cache.go              # Cache[T] interface, ErrCacheMiss, CacheType, CacheOptions
├── memory/cache.go       # MemoryCache[T]: otter-backed store, slog adapter for otter
└── telemetry/
    ├── cache.go          # TelemetryCache[T]: decorator adding spans and metrics
    └── metrics.go        # Metric instruments and status attributes
```

`gocache` must not import its subpackages. `memory` and `telemetry` depend only on `gocache`, not on each other.

## Common Commands

```bash
gofmt -d -s .        # must produce no output
go vet ./...
golangci-lint run    # config in .golangci.yml (v2, nearly all linters enabled)
go test -race ./...
go mod tidy -diff    # must produce no output
```

CI (`.github/workflows/test.yaml`) runs all of these on pull requests and pushes to `main`. Run them before finishing a change. Fix lint issues rather than suppressing them.

Keep `README.md` in sync when changing options, defaults, metrics or span attributes.

## Behavior to Preserve or Know About

- **Misses are errors.** `Get` returns `ErrCacheMiss` when the key is absent or expired. Callers and `TelemetryCache` detect it with `errors.Is`, so new stores must return it, wrapped or not, and must not return `nil` with a zero value.
- **The `bool` from `Set`**: `true` means the key was newly inserted, `false` means an existing value was replaced. The `bool` from `Delete` means the key was present.
- **TTL runs from the last write.** `MemoryCache` uses `otter.ExpiryWriting`: overwriting a key restarts its TTL, reading it does not. A TTL of 0 or less disables expiry.
- **Capacity** counts entries, not bytes. 0 or less falls back to 10,000.
- **Values are not copied.** For reference types such as `[]byte`, the caller and the cache share memory; do not mutate a value after `Set` or `Get`.
- `NewMemoryCache` falls back to `slog.Default()` when the logger is nil. `MemoryCache.Close` stops otter's cleanup goroutine, discards all entries and may be called more than once.
- `TelemetryCache` uses the global tracer provider unless `WithTracerProvider` is given. Keys may be sensitive, so they are written to the `cache.key` span attribute only with `WithKeyAttribute`. Never put keys in metric attributes; that would be unbounded cardinality.
- The span attribute `cache.exist` means the key existed before the operation, so for `Set` it is the negation of the returned `bool`.
- Metric names (`[prefix.]cache.get_total`, `cache.get_total_time`, `cache.set_total_time`, `cache.delete_total_time`, `cache.clear_total_time`) and the `status` values (`hit`, `miss`, `success`, `error`) are externally visible. Treat renaming them as a breaking change.

## Conventions

- All exported identifiers have doc comments.
- Constructors return `(gocache.Cache[T], error)`. Each implementation has a compile-time assertion such as `var _ gocache.Cache[[]byte] = (*MemoryCache[[]byte])(nil)`.
- To add a store, create `gocache/<name>/`, define a `CacheType` constant, and implement every `Cache[T]` method. It must be safe for concurrent use.
- When the `Cache[T]` interface changes, update `TelemetryCache` too. In the decorator, always delegate to `c.cache`, never to `c`.
- Add tests next to the code. For decorator changes, test every method through a wrapped store, including `Close`. Use `testing/synctest` for expiry tests instead of real sleeps.

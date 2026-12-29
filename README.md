# rely-cache

rely-cache provides a generic cache interface for Go, with an in-memory store and an OpenTelemetry wrapper.

| Package             | Description                                                                             |
| ------------------- | --------------------------------------------------------------------------------------- |
| `gocache`           | The `Cache[T]` interface, common options and `ErrCacheMiss`                             |
| `gocache/memory`    | In-memory store backed by [otter](https://github.com/maypok86/otter)                    |
| `gocache/telemetry` | Wrapper that adds traces and metrics to any `Cache[T]`                                  |

## Installation

```bash
go get github.com/relychan/rely-cache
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

	"github.com/relychan/goutils"
	"github.com/relychan/rely-cache/gocache"
	"github.com/relychan/rely-cache/gocache/memory"
)

func main() {
	ctx := context.Background()

	cache, err := memory.NewMemoryCache[string](gocache.CacheOptions{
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
- Values are not copied. If `T` is a slice, map or pointer, do not modify a value after `Set` or `Get`.

### Options

`CacheOptions` can be loaded from JSON or YAML.

| Field      | Default      | Description                                                                                   |
| ---------- | ------------ | --------------------------------------------------------------------------------------------- |
| `capacity` | `10000`      | Maximum number of entries                                                                     |
| `ttl`      | No expiry    | Time-to-live, such as `5m` or `1h`. `Set` restarts it, including on overwrite; `Get` does not |

## Observability

Wrap any cache to record traces and metrics:

```go
cache, err = telemetry.NewTelemetryCache(cache, otel.Meter("my-service"), "myapp")
```

The last required argument is a prefix for metric names, for example `myapp.cache.get_total`. It can be empty.

| Option               | Description                                                                                               |
| -------------------- | --------------------------------------------------------------------------------------------------------- |
| `WithTracerProvider` | Sets the tracer provider. The global provider is used by default                                          |
| `WithKeyAttribute`   | Records the raw key in the `cache.key` span attribute. Off by default because keys may be sensitive       |

### Metrics

> [!NOTE]
> Prometheus may replace dots in the metric name with underscores and add a unit suffix.

| Metric                    | Type      | `status` values         | Description                    |
| ------------------------- | --------- | ----------------------- | ------------------------------ |
| `cache.get_total`         | Counter   | `hit`, `miss`, `error`  | Number of `Get` calls          |
| `cache.get_total_time`    | Histogram | `hit`, `miss`, `error`  | Duration of `Get`, in seconds  |
| `cache.set_total_time`    | Histogram | `success`, `error`      | Duration of `Set`, in seconds  |
| `cache.delete_total_time` | Histogram | `success`, `error`      | Duration of `Delete`, in seconds |
| `cache.clear_total_time`  | Histogram | `success`, `error`      | Duration of `Clear`, in seconds |

### Traces

`Get`, `Set`, `Delete` and `Clear` create the spans `GetCache`, `SetCache`, `DeleteCache` and `ClearCache`.

| Attribute           | Spans           | Description                                                 |
| ------------------- | --------------- | ----------------------------------------------------------- |
| `cache.system.name` | All             | Type of the wrapped store, such as `memory`                 |
| `cache.hit`         | `GetCache`      | Whether the key was found. Not set on errors                |
| `cache.exist`       | `SetCache`, `DeleteCache` | Whether the key existed before the call. Not set on errors |
| `cache.key`         | All but `ClearCache` | The raw key. Only with `WithKeyAttribute`              |

## Development

```bash
go test -race ./...
golangci-lint run
```

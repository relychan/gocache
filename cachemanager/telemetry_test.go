package cachemanager

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/relychan/gocache"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type telemetryFixture struct {
	fixture
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
}

func runTelemetry(t *testing.T, test func(t *testing.T, f telemetryFixture)) {
	t.Helper()

	synctest.Test(t, func(t *testing.T) {
		spans, reader := tracetest.NewSpanRecorder(), sdkmetric.NewManualReader()
		primary, backup := newFake("primary"), newFake("backup")

		cache, err := NewCacheManager(
			[]gocache.Cache[string]{primary, backup}, CacheHealthCheckConfig{}, slog.New(slog.DiscardHandler),
			WithMeter(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), "app"),
			WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))),
		)
		if err != nil {
			t.Fatal(err)
		}
		defer cache.Close(context.Background())

		synctest.Wait()
		test(t, telemetryFixture{fixture{cache.(*CacheManager[string]), primary, backup}, spans, reader})
	})
}

// metrics returns "name{store,index,operation,status}" of data points with the value, or the count of histograms.
func (f telemetryFixture) metrics(t *testing.T) map[string]int64 {
	t.Helper()

	var data metricdata.ResourceMetrics
	if err := f.reader.Collect(context.Background(), &data); err != nil {
		t.Fatal(err)
	}

	result := map[string]int64{}
	add := func(name string, attrs attribute.Set, value int64) {
		id := name + "{"
		for i, key := range []attribute.Key{"cache.system.name", "cache.store.index", "cache.operation", "status"} {
			if v, ok := attrs.Value(key); ok {
				if i > 0 {
					id += ","
				}

				id += v.Emit()
			}
		}

		result[id+"}"] = value
	}

	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch points := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range points.DataPoints {
					add(m.Name, p.Attributes, p.Value)
				}
			case metricdata.Gauge[int64]:
				for _, p := range points.DataPoints {
					add(m.Name, p.Attributes, p.Value)
				}
			case metricdata.Histogram[float64]:
				for _, p := range points.DataPoints {
					add(m.Name, p.Attributes, int64(p.Count))
				}
			}
		}
	}

	return result
}

func (f telemetryFixture) wantMetrics(t *testing.T, want map[string]int64) {
	t.Helper()

	got := f.metrics(t)
	for id, value := range want {
		if actual, ok := got["app.rely_cache.store."+id]; !ok || actual != value {
			t.Errorf("%s: got %d (present: %t), want %d\nall: %v", id, actual, ok, value, got)
		}
	}
}

func TestTelemetry_Failover(t *testing.T) {
	runTelemetry(t, func(t *testing.T, f telemetryFixture) {
		f.set(t, "a", "1")
		f.want(t, "a", "1")
		f.want(t, "b", "")
		f.wantMetrics(t, map[string]int64{
			"operation_time{primary,0,set,success}": 1,
			"operation_time{primary,0,get,hit}":     1,
			"operation_time{primary,0,get,miss}":    1,
			"health_check_time{primary,0,success}":  1,
			"health_check_time{backup,1,success}":   1,
			"healthy{primary,0}":                    1,
			"active{primary,0}":                     1,
			"active{backup,1}":                      0,
			"stale_keys{primary,0}":                 0,
		})

		f.primary.setDown(errDown)
		f.set(t, "a", "2")
		f.set(t, "b", "2")
		pass(5 * time.Second)
		f.wantMetrics(t, map[string]int64{
			"operation_time{primary,0,set,error}":      2,
			"operation_time{backup,1,set,success}":     2,
			"health_check_time{primary,0,error}":       1,
			"health_change_total{primary,0,unhealthy}": 1,
			"healthy{primary,0}":                       0,
			"active{primary,0}":                        0,
			"active{backup,1}":                         1,
			"stale_keys{primary,0}":                    2,
		})

		f.primary.setDown(nil)
		pass(10 * time.Second)
		f.wantMetrics(t, map[string]int64{
			"health_change_total{primary,0,healthy}": 1,
			"healthy{primary,0}":                     1,
			"active{primary,0}":                      1,
			"active{backup,1}":                       0,
			"stale_keys{primary,0}":                  0,
		})

		var got []string
		for _, span := range f.spans.Ended() {
			attrs := attribute.NewSet(span.Attributes()...)
			store, _ := attrs.Value("cache.system.name")
			got = append(got, fmt.Sprintf("%s %s %s", span.Name(), store.Emit(), span.Status().Code))
		}

		// Successful health checks that do not change the health are not traced.
		want := []string{
			"SetCacheStore primary " + codes.Unset.String(),
			"GetCacheStore primary " + codes.Unset.String(),
			"GetCacheStore primary " + codes.Unset.String(),
			"SetCacheStore primary " + codes.Error.String(),
			"SetCacheStore backup " + codes.Unset.String(),
			"SetCacheStore primary " + codes.Error.String(),
			"SetCacheStore backup " + codes.Unset.String(),
			"CheckCacheStore primary " + codes.Error.String(),
			"CheckCacheStore primary " + codes.Unset.String(),
		}
		if !slices.Equal(got, want) {
			t.Errorf("spans:\ngot  %q\nwant %q", got, want)
		}
	})
}

// Problems that are not caused by the store must not be reported as errors of the store.
func TestTelemetry_CallerErrors(t *testing.T) {
	runTelemetry(t, func(t *testing.T, f telemetryFixture) {
		f.primary.mu.Lock()
		f.primary.err = gocache.ErrInvalidValue
		f.primary.mu.Unlock()

		_, _ = f.Get(t.Context(), "a")

		f.primary.mu.Lock()
		f.primary.err, f.primary.hang = nil, true
		f.primary.mu.Unlock()

		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()

		_, _ = f.Get(ctx, "a")

		f.primary.mu.Lock()
		f.primary.hang = false
		f.primary.mu.Unlock()

		_ = f.Clear(t.Context())

		f.wantMetrics(t, map[string]int64{
			"operation_time{primary,0,get,invalid_value}": 1,
			"operation_time{primary,0,get,canceled}":      1,
			"operation_time{primary,0,clear,success}":     1,
			"operation_time{backup,1,clear,success}":      1,
		})
	})
}

func TestTelemetry_CloseStopsGauges(t *testing.T) {
	runTelemetry(t, func(t *testing.T, f telemetryFixture) {
		f.Close(t.Context())

		if value, ok := f.metrics(t)["app.rely_cache.store.healthy{primary,0}"]; ok {
			t.Errorf("gauge is still reported after Close: %d", value)
		}
	})
}

package telemetrycache

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/relychan/gocache"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

var errStore = errors.New("store failure")

// stubCache returns fixed results and counts Close calls.
type stubCache struct {
	value  string
	ok     bool
	err    error
	closed int

	setOptions    gocache.SetOptions
	deleteOptions gocache.DeleteOptions
}

func (*stubCache) Type() gocache.CacheType                       { return "stub" }
func (s *stubCache) Get(context.Context, string) (string, error) { return s.value, s.err }
func (s *stubCache) Set(_ context.Context, _, _ string, opts ...gocache.SetOption) (bool, error) {
	s.setOptions = gocache.NewSetOptions(0, opts...)

	return s.ok, s.err
}
func (s *stubCache) Delete(_ context.Context, _ string, opts ...gocache.DeleteOption) (bool, error) {
	s.deleteOptions = gocache.NewDeleteOptions(opts...)

	return s.ok, s.err
}
func (s *stubCache) Clear(context.Context) error { return s.err }
func (s *stubCache) Close(context.Context)       { s.closed++ }

type fixture struct {
	cache  gocache.Cache[string]
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
}

func newFixture(t *testing.T, store gocache.Cache[string], prefix string, opts ...Option) fixture {
	t.Helper()

	spans := tracetest.NewSpanRecorder()
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))

	cache, err := NewTelemetryCache(store, meter, prefix, append(opts, WithTracerProvider(provider))...)
	if err != nil {
		t.Fatalf("failed to create cache: %s", err)
	}

	return fixture{cache: cache, spans: spans, reader: reader}
}

// span returns the only ended span and its attributes.
func (f fixture) span(t *testing.T) (sdktrace.ReadOnlySpan, map[attribute.Key]attribute.Value) {
	t.Helper()

	ended := f.spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("spans: got %d, want 1", len(ended))
	}

	attrs := map[attribute.Key]attribute.Value{}
	for _, kv := range ended[0].Attributes() {
		attrs[kv.Key] = kv.Value
	}

	return ended[0], attrs
}

// statuses returns the status attribute of the single data point of each metric.
func (f fixture) statuses(t *testing.T) map[string]string {
	t.Helper()

	var data metricdata.ResourceMetrics
	if err := f.reader.Collect(context.Background(), &data); err != nil {
		t.Fatalf("failed to collect metrics: %s", err)
	}

	result := map[string]string{}

	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			var sets []attribute.Set

			switch points := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range points.DataPoints {
					sets = append(sets, p.Attributes)
				}
			case metricdata.Histogram[float64]:
				if m.Unit != "s" {
					t.Errorf("%s: got unit %q, want s", m.Name, m.Unit)
				}

				for _, p := range points.DataPoints {
					sets = append(sets, p.Attributes)
				}
			}

			if len(sets) != 1 || sets[0].Len() != 1 {
				t.Fatalf("%s: unexpected data points: %v", m.Name, sets)
			}

			status, _ := sets[0].Value("status")
			result[m.Name] = status.AsString()
		}
	}

	return result
}

func TestTelemetryCache_Operations(t *testing.T) {
	get := func(c gocache.Cache[string]) (any, error) { return c.Get(context.Background(), "k") }
	set := func(c gocache.Cache[string]) (any, error) { return c.Set(context.Background(), "k", "v") }
	del := func(c gocache.Cache[string]) (any, error) { return c.Delete(context.Background(), "k") }
	clr := func(c gocache.Cache[string]) (any, error) { return nil, c.Clear(context.Background()) }
	miss := fmt.Errorf("wrapped: %w", gocache.ErrCacheMiss)

	testCases := []struct {
		name     string
		store    stubCache
		call     func(gocache.Cache[string]) (any, error)
		want     any
		span     string
		code     codes.Code
		attr     attribute.Key // expected boolean attribute, if any
		attrWant bool
		metrics  []string
		status   string
	}{
		{"get hit", stubCache{value: "v"}, get, "v", "GetCache", codes.Ok, "cache.hit", true, []string{"get_total", "get_total_time"}, "hit"},
		{"get miss", stubCache{err: miss}, get, "", "GetCache", codes.Unset, "cache.hit", false, []string{"get_total", "get_total_time"}, "miss"},
		{"get error", stubCache{err: errStore}, get, "", "GetCache", codes.Error, "", false, []string{"get_total", "get_total_time"}, "error"},
		{"set new", stubCache{ok: true}, set, true, "SetCache", codes.Ok, "cache.exist", false, []string{"set_total_time"}, "success"},
		{"set existing", stubCache{ok: false}, set, false, "SetCache", codes.Ok, "cache.exist", true, []string{"set_total_time"}, "success"},
		{"set error", stubCache{err: errStore}, set, false, "SetCache", codes.Error, "", false, []string{"set_total_time"}, "error"},
		{"delete present", stubCache{ok: true}, del, true, "DeleteCache", codes.Ok, "cache.exist", true, []string{"delete_total_time"}, "success"},
		{"delete absent", stubCache{ok: false}, del, false, "DeleteCache", codes.Ok, "cache.exist", false, []string{"delete_total_time"}, "success"},
		{"delete error", stubCache{err: errStore}, del, false, "DeleteCache", codes.Error, "", false, []string{"delete_total_time"}, "error"},
		{"clear", stubCache{}, clr, nil, "ClearCache", codes.Ok, "", false, []string{"clear_total_time"}, "success"},
		{"clear error", stubCache{err: errStore}, clr, nil, "ClearCache", codes.Error, "", false, []string{"clear_total_time"}, "error"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, &tc.store, "app")

			got, err := tc.call(f.cache)
			if got != tc.want || !errors.Is(err, tc.store.err) {
				t.Errorf("result: got (%v, %v), want (%v, %v)", got, err, tc.want, tc.store.err)
			}

			span, attrs := f.span(t)
			if span.Name() != tc.span || span.Status().Code != tc.code {
				t.Errorf("span: got %s (%s), want %s (%s)", span.Name(), span.Status().Code, tc.span, tc.code)
			}

			if attrs["cache.system.name"].AsString() != "stub" {
				t.Errorf("unexpected cache.system.name: %v", attrs)
			}

			if _, ok := attrs["cache.key"]; ok {
				t.Error("cache.key must not be recorded by default")
			}

			if tc.attr != "" {
				if value, ok := attrs[tc.attr]; !ok || value.AsBool() != tc.attrWant {
					t.Errorf("%s: got %v (present: %t), want %t", tc.attr, value.AsBool(), ok, tc.attrWant)
				}
			}

			statuses := f.statuses(t)
			if len(statuses) != len(tc.metrics) {
				t.Errorf("metrics: got %v, want %v", statuses, tc.metrics)
			}

			for _, name := range tc.metrics {
				if status := statuses["app.rely_cache."+name]; status != tc.status {
					t.Errorf("%s: got status %q, want %q", name, status, tc.status)
				}
			}
		})
	}
}

func TestTelemetryCache_Close(t *testing.T) {
	store := &stubCache{}
	newFixture(t, store, "").cache.Close(context.Background())

	if store.closed != 1 {
		t.Errorf("underlying Close calls: got %d, want 1", store.closed)
	}
}

func TestTelemetryCache_WithKeyAttribute(t *testing.T) {
	f := newFixture(t, &stubCache{value: "v"}, "", WithKeyAttribute())

	if _, err := f.cache.Get(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}

	if _, attrs := f.span(t); attrs["cache.key"].AsString() != "k" {
		t.Errorf("cache.key: got %q, want k", attrs["cache.key"].AsString())
	}

	// An empty prefix must not leave a leading dot in metric names.
	if status := f.statuses(t)["rely_cache.get_total"]; status != "hit" {
		t.Errorf("rely_cache.get_total: got status %q, want hit", status)
	}
}

func TestTelemetryCache_Type(t *testing.T) {
	if got := newFixture(t, &stubCache{}, "").cache.Type(); got != "stub" {
		t.Errorf("Type(): got %q, want stub", got)
	}
}

type checkedCache struct{ stubCache }

func (*checkedCache) HealthCheck(context.Context) error { return errStore }

func TestTelemetryCache_HealthCheck(t *testing.T) {
	for want, store := range map[error]gocache.Cache[string]{nil: &stubCache{}, errStore: &checkedCache{}} {
		err := newFixture(t, store, "").cache.(gocache.HealthChecker).HealthCheck(
			context.Background(),
		)
		if !errors.Is(err, want) {
			t.Errorf("HealthCheck(): got %v, want %v", err, want)
		}
	}
}

func TestTelemetryCache_ForwardsOptions(t *testing.T) {
	store := &stubCache{}
	f := newFixture(t, store, "")

	_, _ = f.cache.Set(t.Context(), "a", "1", gocache.WithTTL(time.Minute))
	_, _ = f.cache.Delete(t.Context(), "a", gocache.WithPrefix())

	if store.setOptions.TTL != time.Minute || !store.deleteOptions.Prefix {
		t.Errorf("options: got %+v and %+v", store.setOptions, store.deleteOptions)
	}
}

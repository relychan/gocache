package cachemanager

import (
	"context"
	"errors"
	"time"

	"github.com/relychan/gocache"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const instrumentationName = "cache/manager"

// operation is the value of the cache.operation attribute.
type operation string

const (
	operationGet    operation = "get"
	operationSet    operation = "set"
	operationDelete operation = "delete"
	operationClear  operation = "clear"
)

var spanNames = map[operation]string{
	operationGet:    "GetCacheStore",
	operationSet:    "SetCacheStore",
	operationDelete: "DeleteCacheStore",
	operationClear:  "ClearCacheStore",
}

var (
	statusHit       = attribute.String("status", "hit")
	statusMiss      = attribute.String("status", "miss")
	statusSuccess   = attribute.String("status", "success")
	statusError     = attribute.String("status", "error")
	statusCanceled  = attribute.String("status", "canceled")
	statusInvalid   = attribute.String("status", "invalid_value")
	statusHealthy   = attribute.String("status", "healthy")
	statusUnhealthy = attribute.String("status", "unhealthy")
)

// durationBuckets covers in-memory stores (microseconds) as well as remote stores (up to seconds).
var durationBuckets = metric.WithExplicitBucketBoundaries(
	0.000001, 0.000005, 0.00001, 0.00005, 0.0001, 0.0005,
	0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5,
)

type options struct {
	meter          metric.Meter
	metricsPrefix  string
	tracerProvider trace.TracerProvider
}

// Option customizes the telemetry of the cache manager.
type Option func(*options)

// WithMeter sets the meter and the prefix of metric names. The global meter provider is used by default.
// Managers that share a meter need different prefixes.
func WithMeter(meter metric.Meter, prefix string) Option {
	return func(o *options) {
		o.meter = meter
		o.metricsPrefix = prefix
	}
}

// WithTracerProvider sets the tracer provider. The global provider is used by default.
func WithTracerProvider(provider trace.TracerProvider) Option {
	return func(o *options) {
		o.tracerProvider = provider
	}
}

// storeState is a snapshot of a store that is observed by gauges.
type storeState struct {
	healthy   int64 // 1 or 0
	active    int64 // 1 or 0
	staleKeys int64
}

type telemetry struct {
	tracer          trace.Tracer
	operationTime   metric.Float64Histogram
	healthCheckTime metric.Float64Histogram
	healthChanges   metric.Int64Counter
	registration    metric.Registration
	// stores holds attributes that identify each store.
	stores [][]attribute.KeyValue
}

func newTelemetry(
	types []gocache.CacheType,
	getStates func() []storeState,
	opts []Option,
) (*telemetry, error) {
	var conf options

	for _, opt := range opts {
		opt(&conf)
	}

	if conf.meter == nil {
		conf.meter = otel.Meter(instrumentationName)
	}

	if conf.tracerProvider == nil {
		conf.tracerProvider = otel.GetTracerProvider()
	}

	prefix := "rely_cache.store."
	if conf.metricsPrefix != "" {
		prefix = conf.metricsPrefix + "." + prefix
	}

	result := &telemetry{tracer: conf.tracerProvider.Tracer(instrumentationName)}

	for i, cacheType := range types {
		result.stores = append(result.stores, []attribute.KeyValue{
			attribute.String("cache.system.name", string(cacheType)),
			attribute.Int("cache.store.index", i),
		})
	}

	var err error

	result.operationTime, err = conf.meter.Float64Histogram(
		prefix+"operation_time",
		metric.WithDescription("Duration of operations on each cache store, in seconds"),
		metric.WithUnit("s"),
		durationBuckets,
	)
	if err != nil {
		return nil, err
	}

	result.healthCheckTime, err = conf.meter.Float64Histogram(
		prefix+"health_check_time",
		metric.WithDescription("Duration of health checks on each cache store, in seconds"),
		metric.WithUnit("s"),
		durationBuckets,
	)
	if err != nil {
		return nil, err
	}

	result.healthChanges, err = conf.meter.Int64Counter(
		prefix+"health_change_total",
		metric.WithDescription(
			"Number of times that each cache store becomes healthy or unhealthy",
		),
	)
	if err != nil {
		return nil, err
	}

	err = result.observeStates(conf.meter, prefix, getStates)
	if err != nil {
		return nil, err
	}

	return result, nil
}

func (t *telemetry) observeStates(
	meter metric.Meter,
	prefix string,
	getStates func() []storeState,
) error {
	healthy, err := meter.Int64ObservableGauge(
		prefix+"healthy",
		metric.WithDescription("Whether the cache store is healthy (1) or not (0)"),
	)
	if err != nil {
		return err
	}

	active, err := meter.Int64ObservableGauge(
		prefix+"active",
		metric.WithDescription("Whether the cache store is serving requests (1) or not (0)"),
	)
	if err != nil {
		return err
	}

	staleKeys, err := meter.Int64ObservableGauge(
		prefix+"stale_keys",
		metric.WithDescription(
			"Number of keys to be removed from the cache store because it missed later writes",
		),
	)
	if err != nil {
		return err
	}

	t.registration, err = meter.RegisterCallback(
		func(_ context.Context, observer metric.Observer) error {
			for i, state := range getStates() {
				attrs := metric.WithAttributes(t.stores[i]...)

				observer.ObserveInt64(healthy, state.healthy, attrs)
				observer.ObserveInt64(active, state.active, attrs)
				observer.ObserveInt64(staleKeys, state.staleKeys, attrs)
			}

			return nil
		},
		healthy, active, staleKeys,
	)

	return err
}

// start a span for an operation on the store. The returned function ends it and records the duration.
func (t *telemetry) start(
	ctx context.Context,
	index int,
	op operation,
) (context.Context, func(error)) {
	startTime := time.Now()

	ctx, span := t.tracer.Start(
		ctx,
		spanNames[op],
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(t.stores[index]...),
	)

	return ctx, func(err error) {
		defer span.End()

		duration := time.Since(startTime).Seconds()
		status := operationStatus(ctx, op, err)

		switch status {
		case statusHit, statusMiss:
			span.SetAttributes(attribute.Bool("cache.hit", status == statusHit))
		case statusSuccess:
		default:
			recordError(span, err)
		}

		t.operationTime.Record(
			ctx,
			duration,
			metric.WithAttributes(t.stores[index]...),
			metric.WithAttributes(attribute.String("cache.operation", string(op)), status),
		)
	}
}

func (t *telemetry) recordHealthCheck(
	ctx context.Context,
	index int,
	duration time.Duration,
	err error,
) {
	status := statusSuccess
	if err != nil {
		status = statusError
	}

	t.healthCheckTime.Record(
		ctx,
		duration.Seconds(),
		metric.WithAttributes(t.stores[index]...),
		metric.WithAttributes(status),
	)
}

func (t *telemetry) recordHealthChange(ctx context.Context, index int, status attribute.KeyValue) {
	t.healthChanges.Add(
		ctx,
		1,
		metric.WithAttributes(t.stores[index]...),
		metric.WithAttributes(status),
	)
}

// traceHealthChange creates a span for a health check that changed the health of the store.
// Other health checks are not traced because they are frequent and do not carry any information.
func (t *telemetry) traceHealthChange(
	ctx context.Context,
	index int,
	startTime time.Time,
	err error,
) {
	_, span := t.tracer.Start(
		ctx,
		"CheckCacheStore",
		trace.WithTimestamp(startTime),
		trace.WithAttributes(t.stores[index]...),
		trace.WithAttributes(attribute.Bool("cache.store.healthy", err == nil)),
	)
	defer span.End()

	if err != nil {
		recordError(span, err)
	}
}

func (t *telemetry) close() error {
	return t.registration.Unregister()
}

func operationStatus(ctx context.Context, op operation, err error) attribute.KeyValue {
	switch {
	case err == nil && op == operationGet:
		return statusHit
	case err == nil:
		return statusSuccess
	case errors.Is(err, gocache.ErrCacheMiss):
		return statusMiss
	case errors.Is(err, gocache.ErrInvalidValue):
		return statusInvalid
	case ctx.Err() != nil:
		return statusCanceled
	default:
		return statusError
	}
}

func recordError(span trace.Span, err error) {
	span.SetStatus(codes.Error, err.Error())
	span.RecordError(err)
}

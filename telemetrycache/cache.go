// Package telemetrycache wraps cache stores with OpenTelemetry traces and metrics.
package telemetrycache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/relychan/gocache"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// TelemetryCache wraps the cache store with tracing and telemetry.
type TelemetryCache[T any] struct {
	cache      gocache.Cache[T]
	tracer     trace.Tracer
	metrics    CacheMetrics
	recordKeys bool
}

type options struct {
	tracerProvider trace.TracerProvider
	recordKeys     bool
}

// Option customizes the telemetry cache.
type Option func(*options)

// WithTracerProvider sets the tracer provider. The global provider is used by default.
func WithTracerProvider(provider trace.TracerProvider) Option {
	return func(o *options) {
		o.tracerProvider = provider
	}
}

// WithKeyAttribute records the raw cache key in the cache.key attribute of spans.
// It is disabled by default because keys may contain sensitive data.
func WithKeyAttribute() Option {
	return func(o *options) {
		o.recordKeys = true
	}
}

// NewTelemetryCache creates a telemetry cache store.
func NewTelemetryCache[T any](
	cache gocache.Cache[T],
	meter metric.Meter,
	metricsPrefix string,
	opts ...Option,
) (gocache.Cache[T], error) {
	var conf options

	for _, opt := range opts {
		opt(&conf)
	}

	if conf.tracerProvider == nil {
		conf.tracerProvider = otel.GetTracerProvider()
	}

	metrics, err := newMetrics(meter, metricsPrefix)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize metrics: %w", err)
	}

	return &TelemetryCache[T]{
		cache:      cache,
		tracer:     conf.tracerProvider.Tracer("cache/" + string(cache.Type())),
		metrics:    *metrics,
		recordKeys: conf.recordKeys,
	}, nil
}

var (
	_ gocache.Cache[[]byte] = (*TelemetryCache[[]byte])(nil)
	_ gocache.HealthChecker = (*TelemetryCache[[]byte])(nil)
)

// Type returns the type name of the cache store.
func (c *TelemetryCache[T]) Type() gocache.CacheType {
	return c.cache.Type()
}

// Get the cache value by key.
func (c *TelemetryCache[T]) Get(ctx context.Context, key string) (T, error) {
	ctx, span := c.startSpan(ctx, "GetCache", key)
	defer span.End()

	startTime := time.Now()

	value, err := c.cache.Get(ctx, key)
	execTime := time.Since(startTime).Seconds()

	if err == nil {
		span.SetAttributes(attribute.Bool("cache.hit", true))
		span.SetStatus(codes.Ok, "")

		optionAttrs := metric.WithAttributes(cacheStatusHitAttribute)

		c.metrics.cacheGetCounter.Add(ctx, 1, optionAttrs)
		c.metrics.cacheGetTotalTime.Record(ctx, execTime, optionAttrs)

		return value, nil
	}

	var optionAttrs metric.MeasurementOption

	if errors.Is(err, gocache.ErrCacheMiss) {
		span.SetAttributes(attribute.Bool("cache.hit", false))

		optionAttrs = metric.WithAttributes(cacheStatusMissAttribute)
	} else {
		span.SetStatus(codes.Error, err.Error())
		span.RecordError(err)

		optionAttrs = metric.WithAttributes(cacheStatusErrorAttribute)
	}

	c.metrics.cacheGetCounter.Add(ctx, 1, optionAttrs)
	c.metrics.cacheGetTotalTime.Record(ctx, execTime, optionAttrs)

	return value, err
}

// Set adds or replaces the cache value by key. It returns true if the key was newly added.
func (c *TelemetryCache[T]) Set(
	ctx context.Context,
	key string,
	value T,
	opts ...gocache.SetOption,
) (bool, error) {
	ctx, span := c.startSpan(ctx, "SetCache", key)
	defer span.End()

	startTime := time.Now()

	inserted, err := c.cache.Set(ctx, key, value, opts...)
	execTime := time.Since(startTime).Seconds()

	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		span.RecordError(err)

		c.metrics.cacheSetTotalTime.Record(
			ctx,
			execTime,
			metric.WithAttributes(cacheStatusErrorAttribute),
		)

		return inserted, err
	}

	span.SetAttributes(attribute.Bool("cache.exist", !inserted))
	span.SetStatus(codes.Ok, "")

	c.metrics.cacheSetTotalTime.Record(
		ctx,
		execTime,
		metric.WithAttributes(cacheStatusSuccessAttribute),
	)

	return inserted, nil
}

// Delete the cache value by key, or all keys with the prefix if [gocache.WithPrefix] is set.
func (c *TelemetryCache[T]) Delete(
	ctx context.Context,
	key string,
	opts ...gocache.DeleteOption,
) (bool, error) {
	ctx, span := c.startSpan(ctx, "DeleteCache", key)
	defer span.End()

	startTime := time.Now()

	present, err := c.cache.Delete(ctx, key, opts...)
	execTime := time.Since(startTime).Seconds()

	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		span.RecordError(err)

		c.metrics.cacheDeleteTotalTime.Record(
			ctx,
			execTime,
			metric.WithAttributes(cacheStatusErrorAttribute),
		)

		return present, err
	}

	span.SetAttributes(attribute.Bool("cache.exist", present))
	span.SetStatus(codes.Ok, "")

	c.metrics.cacheDeleteTotalTime.Record(
		ctx,
		execTime,
		metric.WithAttributes(cacheStatusSuccessAttribute),
	)

	return present, nil
}

// Clear all cache values.
func (c *TelemetryCache[T]) Clear(ctx context.Context) error {
	ctx, span := c.startSpan(ctx, "ClearCache", "")
	defer span.End()

	startTime := time.Now()

	err := c.cache.Clear(ctx)
	execTime := time.Since(startTime).Seconds()

	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		span.RecordError(err)

		c.metrics.cacheClearTotalTime.Record(
			ctx,
			execTime,
			metric.WithAttributes(cacheStatusErrorAttribute),
		)

		return err
	}

	span.SetStatus(codes.Ok, "")

	c.metrics.cacheClearTotalTime.Record(
		ctx,
		execTime,
		metric.WithAttributes(cacheStatusSuccessAttribute),
	)

	return nil
}

// HealthCheck checks the underlying cache store. Stores that do not support health checks are always healthy.
func (c *TelemetryCache[T]) HealthCheck(ctx context.Context) error {
	if checker, ok := c.cache.(gocache.HealthChecker); ok {
		return checker.HealthCheck(ctx)
	}

	return nil
}

// Close closes the underlying cache store.
func (c *TelemetryCache[T]) Close(ctx context.Context) {
	c.cache.Close(ctx)
}

func (c *TelemetryCache[T]) startSpan(
	ctx context.Context,
	name string,
	key string,
) (context.Context, trace.Span) {
	ctx, span := c.tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient))

	span.SetAttributes(attribute.String("cache.system.name", string(c.Type())))

	if c.recordKeys && key != "" {
		span.SetAttributes(attribute.String("cache.key", key))
	}

	return ctx, span
}

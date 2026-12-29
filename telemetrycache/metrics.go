package telemetrycache

import (
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// CacheMetrics holds meters for cache operations.
type CacheMetrics struct {
	cacheGetCounter      metric.Int64Counter
	cacheGetTotalTime    metric.Float64Histogram
	cacheSetTotalTime    metric.Float64Histogram
	cacheDeleteTotalTime metric.Float64Histogram
	cacheClearTotalTime  metric.Float64Histogram
}

// durationBuckets covers in-memory stores (microseconds) as well as remote stores (up to seconds).
var durationBuckets = metric.WithExplicitBucketBoundaries(
	0.000001, 0.000005, 0.00001, 0.00005, 0.0001, 0.0005,
	0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5,
)

var (
	cacheStatusSuccessAttribute = attribute.String("status", "success")
	cacheStatusHitAttribute     = attribute.String("status", "hit")
	cacheStatusMissAttribute    = attribute.String("status", "miss")
	cacheStatusErrorAttribute   = attribute.String("status", "error")
)

func newMetrics(meter metric.Meter, metricsPrefix string) (*CacheMetrics, error) {
	if metricsPrefix != "" {
		metricsPrefix += "."
	}

	var err error

	meters := &CacheMetrics{}

	meters.cacheGetCounter, err = meter.Int64Counter(
		metricsPrefix+"rely_cache.get_total",
		metric.WithDescription("Total number of cache operations with hit status"),
	)
	if err != nil {
		return nil, err
	}

	meters.cacheGetTotalTime, err = newDurationHistogram(
		meter,
		metricsPrefix+"rely_cache.get_total_time",
		"Total time taken to get cache entry requests, in seconds",
	)
	if err != nil {
		return nil, err
	}

	meters.cacheSetTotalTime, err = newDurationHistogram(
		meter,
		metricsPrefix+"rely_cache.set_total_time",
		"Total time taken to set cache entry requests, in seconds",
	)
	if err != nil {
		return nil, err
	}

	meters.cacheDeleteTotalTime, err = newDurationHistogram(
		meter,
		metricsPrefix+"rely_cache.delete_total_time",
		"Total time taken to delete cache entry requests, in seconds",
	)
	if err != nil {
		return nil, err
	}

	meters.cacheClearTotalTime, err = newDurationHistogram(
		meter,
		metricsPrefix+"rely_cache.clear_total_time",
		"Total time taken to clear all cache entries, in seconds",
	)
	if err != nil {
		return nil, err
	}

	return meters, nil
}

func newDurationHistogram(
	meter metric.Meter,
	name string,
	description string,
) (metric.Float64Histogram, error) {
	return meter.Float64Histogram(
		name,
		metric.WithDescription(description),
		metric.WithUnit("s"),
		durationBuckets,
	)
}

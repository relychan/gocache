package cachemanager

import (
	"time"

	"github.com/relychan/goutils"
)

// CacheHealthCheckConfig represents configurations to decide whether a store is healthy.
type CacheHealthCheckConfig struct {
	// Interval between health checks of each store. Defaults to 5 seconds.
	Interval goutils.Duration `json:"interval,omitempty" jsonschema:"default=5s" yaml:"interval,omitempty"`
	// Timeout of each health check. Defaults to 1 second.
	Timeout goutils.Duration `json:"timeout,omitempty" jsonschema:"default=1s" yaml:"timeout,omitempty"`
	// Number of consecutive failed operations that make a store unhealthy. Defaults to 3.
	// A failed health check makes the store unhealthy immediately.
	FailureThreshold int `json:"failureThreshold,omitempty" jsonschema:"minimum=0,default=3" yaml:"failureThreshold,omitempty"`
	// Number of consecutive successful health checks that make a store healthy again. Defaults to 2.
	SuccessThreshold int `json:"successThreshold,omitempty" jsonschema:"minimum=0,default=2" yaml:"successThreshold,omitempty"`
}

// GetInterval returns the interval between health checks. Defaults to 5 seconds.
func (hc CacheHealthCheckConfig) GetInterval() time.Duration {
	if hc.Interval <= 0 {
		return 5 * time.Second
	}

	return time.Duration(hc.Interval)
}

// GetTimeout returns the timeout of each health check. Defaults to 1 second.
func (hc CacheHealthCheckConfig) GetTimeout() time.Duration {
	if hc.Timeout <= 0 {
		return time.Second
	}

	return time.Duration(hc.Timeout)
}

// GetFailureThreshold returns the number of failed operations that make a store unhealthy. Defaults to 3.
func (hc CacheHealthCheckConfig) GetFailureThreshold() int {
	if hc.FailureThreshold <= 0 {
		return 3
	}

	return hc.FailureThreshold
}

// GetSuccessThreshold returns the number of successful checks that make a store healthy. Defaults to 2.
func (hc CacheHealthCheckConfig) GetSuccessThreshold() int {
	if hc.SuccessThreshold <= 0 {
		return 2
	}

	return hc.SuccessThreshold
}

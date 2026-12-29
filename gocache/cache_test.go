package gocache

import (
	"testing"
	"time"

	"github.com/relychan/goutils"
)

func TestCacheOptions(t *testing.T) {
	for input, want := range map[int]int{-1: 10_000, 0: 10_000, 1: 1, 50_000: 50_000} {
		if got := (CacheOptions{Capacity: input}).GetCapacity(); got != want {
			t.Errorf("GetCapacity() with %d: got %d, want %d", input, got, want)
		}
	}

	if got := (CacheOptions{}).GetTTL(); got != 0 {
		t.Errorf("GetTTL() default: got %s, want 0", got)
	}

	if got := (CacheOptions{TTL: goutils.Duration(time.Minute)}).GetTTL(); got != time.Minute {
		t.Errorf("GetTTL(): got %s, want 1m", got)
	}
}

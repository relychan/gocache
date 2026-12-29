package cachemanager

import (
	"context"
	"sync"
	"time"

	"github.com/relychan/gocache"
)

// clearTimeout limits how long the health check of a store can be blocked by clearing it.
const clearTimeout = time.Minute

// store tracks the state of a cache store.
type store[T any] struct {
	cache gocache.Cache[T]
	conf  CacheHealthCheckConfig
	// wake requests a health check before the next interval.
	wake chan struct{}

	mu        sync.Mutex
	healthy   bool
	failures  int
	successes int
	journal   journal
	// used is true if a fallback store may hold values that become stale when a preferred store is active.
	used bool
}

func newStore[T any](cache gocache.Cache[T], conf CacheHealthCheckConfig) *store[T] {
	return &store[T]{
		cache:   cache,
		conf:    conf,
		wake:    make(chan struct{}, 1),
		healthy: true,
	}
}

func (s *store[T]) isHealthy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.healthy && s.journal.all == 0
}

// isClean checks if the store is healthy and does not have any stale value.
func (s *store[T]) isClean() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.healthy && s.journal.isEmpty()
}

// canRead checks if the store is healthy and its value of the key is not stale.
func (s *store[T]) canRead(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, stale := s.journal.keys[key]

	return s.healthy && s.journal.all == 0 && !stale
}

// beginWrite returns the journal version of the key if the store is available.
// Otherwise, it records that the store misses the write.
func (s *store[T]) beginWrite(key string, fallback bool) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.healthy || s.journal.all != 0 {
		s.journal.add(key)

		return 0, false
	}

	s.used = s.used || fallback

	return s.journal.keys[key], true
}

func (s *store[T]) endWrite(key string, version uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failures = 0
	s.journal.remove(key, version)
}

func (s *store[T]) addStaleKey(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.journal.add(key)
}

func (s *store[T]) addAllStale() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.journal.addAll()
}

func (s *store[T]) succeed() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failures = 0
}

// fail records a failed operation. It returns true if the store becomes unhealthy.
func (s *store[T]) fail() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failures++

	if s.failures < s.conf.GetFailureThreshold() {
		return false
	}

	return s.markUnhealthy()
}

func (s *store[T]) markUnhealthy() bool {
	changed := s.healthy
	s.healthy = false
	s.successes = 0

	return changed
}

func (s *store[T]) requestCheck() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// staleKeys returns the number of keys to be removed. It is maxJournalKeys if the whole store will be cleared.
func (s *store[T]) staleKeys() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.journal.all != 0 {
		return maxJournalKeys
	}

	return len(s.journal.keys)
}

// update the health from the result of the probe, and remove stale values if it succeeded.
// It returns true if the health is changed.
func (s *store[T]) update(ctx context.Context, err error) (bool, error) {
	if err == nil {
		err = s.reconcile(ctx)
	}

	if ctx.Err() != nil {
		// The manager is closing.
		return false, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err != nil {
		return s.markUnhealthy(), err
	}

	if s.healthy {
		return false, nil
	}

	s.successes++

	if s.successes < s.conf.GetSuccessThreshold() {
		return false, nil
	}

	s.healthy = true
	s.failures = 0

	return true, nil
}

func (s *store[T]) probe(ctx context.Context) error {
	checker, ok := s.cache.(gocache.HealthChecker)
	if !ok {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, s.conf.GetTimeout())
	defer cancel()

	return checker.HealthCheck(ctx)
}

// reconcile removes values that may be stale because the store missed later writes.
func (s *store[T]) reconcile(ctx context.Context) error {
	s.mu.Lock()
	keys, all := s.journal.snapshot()
	s.mu.Unlock()

	if all != 0 {
		err := s.clear(ctx)
		if err != nil {
			return err
		}

		s.mu.Lock()
		s.journal.removeAll(all)
		s.mu.Unlock()
	}

	for key, version := range keys {
		err := s.deleteKey(ctx, key)
		if err != nil {
			return err
		}

		s.mu.Lock()
		s.journal.remove(key, version)
		s.mu.Unlock()
	}

	return nil
}

// discard clears a fallback store that is no longer active, so it does not return old values in the next failover.
func (s *store[T]) discard(ctx context.Context) error {
	s.mu.Lock()
	used := s.used
	s.used = false
	s.mu.Unlock()

	if !used {
		return nil
	}

	err := s.clear(ctx)
	if err != nil {
		s.mu.Lock()
		s.used = true
		s.mu.Unlock()
	}

	return err
}

func (s *store[T]) isUsed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.used
}

func (s *store[T]) clear(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, clearTimeout)
	defer cancel()

	return s.cache.Clear(ctx)
}

func (s *store[T]) deleteKey(ctx context.Context, key string) error {
	ctx, cancel := context.WithTimeout(ctx, s.conf.GetTimeout())
	defer cancel()

	_, err := s.cache.Delete(ctx, key)

	return err
}

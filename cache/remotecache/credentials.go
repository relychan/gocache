package remotecache

import (
	"context"
	"sync"
	"time"
)

const (
	// Azure requires a new token at least 3 minutes before the current one expires. Azure and Google libraries
	// return their cached token until about 5 minutes before it expires, so asking earlier is useless.
	maxRefreshMargin = 4*time.Minute + 30*time.Second
	// Timeout of a call to the provider. It does not depend on the caller, because callers share the result.
	providerTimeout = 30 * time.Second
	// Delay before calling the provider again after an error, or if it returns the same credentials.
	minRefreshDelay = time.Second
	maxRetryDelay   = 15 * time.Second
)

// CredentialsProvider returns credentials that change over time, such as access tokens.
// Implementations must be safe for concurrent use.
type CredentialsProvider interface {
	// GetCredentials returns the current credentials. If ExpiresAt is set, stores reuse them and authenticate
	// open connections again before they expire. Otherwise, it is called for every new connection.
	GetCredentials(ctx context.Context) (Credentials, error)
}

// CredentialsProviderFunc is a function that implements CredentialsProvider.
type CredentialsProviderFunc func(ctx context.Context) (Credentials, error)

// GetCredentials calls the function.
func (f CredentialsProviderFunc) GetCredentials(ctx context.Context) (Credentials, error) {
	return f(ctx)
}

// CredentialsCache shares credentials between connections and renews them before they expire.
type CredentialsCache struct {
	provider CredentialsProvider

	mu        sync.Mutex
	current   Credentials
	refreshAt time.Time
	retryAt   time.Time // earliest time of the next attempt after an error
	lastErr   error
	attempt   *credentialsAttempt // nil if the provider is not being called
}

type credentialsAttempt struct {
	done        chan struct{}
	credentials Credentials
	err         error
}

// NewCredentialsCache creates a cache of credentials.
func NewCredentialsCache(provider CredentialsProvider) *CredentialsCache {
	return &CredentialsCache{provider: provider}
}

// Get returns valid credentials and the time to call it again. The time is zero if they do not need to be renewed.
//
// Credentials that are still valid are returned immediately while they are being renewed in the background,
// so a slow or unavailable provider does not affect connections until they expire.
func (cc *CredentialsCache) Get(ctx context.Context) (Credentials, time.Time, error) {
	cc.mu.Lock()

	now := time.Now()
	valid := now.Before(cc.current.ExpiresAt)

	if valid && now.Before(cc.refreshAt) {
		defer cc.mu.Unlock()

		return cc.current, cc.refreshAt, nil
	}

	if cc.attempt == nil && !now.Before(cc.retryAt) {
		cc.attempt = &credentialsAttempt{done: make(chan struct{})}

		go cc.run(context.WithoutCancel(ctx), cc.attempt)
	}

	if valid {
		defer cc.mu.Unlock()

		return cc.current, later(cc.retryAt, now.Add(minRefreshDelay)), nil
	}

	attempt, lastErr := cc.attempt, cc.lastErr
	cc.mu.Unlock()

	if attempt == nil {
		return Credentials{}, time.Time{}, lastErr
	}

	select {
	case <-attempt.done:
	case <-ctx.Done():
		return Credentials{}, time.Time{}, ctx.Err()
	}

	if attempt.err != nil {
		return Credentials{}, time.Time{}, attempt.err
	}

	return attempt.credentials, refreshTime(attempt.credentials), nil
}

func (cc *CredentialsCache) run(ctx context.Context, attempt *credentialsAttempt) {
	ctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()

	attempt.credentials, attempt.err = cc.provider.GetCredentials(ctx)

	cc.mu.Lock()
	defer cc.mu.Unlock()
	defer close(attempt.done)

	cc.attempt = nil
	cc.lastErr = attempt.err

	if attempt.err != nil {
		// Retry more often when the current credentials are about to expire.
		delay := min(time.Until(cc.current.ExpiresAt)/4, maxRetryDelay)
		cc.retryAt = time.Now().Add(max(delay, minRefreshDelay))

		return
	}

	cc.retryAt = time.Time{}
	cc.current = attempt.credentials
	cc.refreshAt = refreshTime(attempt.credentials)
}

// refreshTime returns the time to renew the credentials, or zero if they do not expire.
func refreshTime(credentials Credentials) time.Time {
	if credentials.ExpiresAt.IsZero() {
		return time.Time{}
	}

	now := time.Now()
	margin := min(credentials.ExpiresAt.Sub(now)/4, maxRefreshMargin)

	return later(credentials.ExpiresAt.Add(-margin), now.Add(minRefreshDelay))
}

func later(a time.Time, b time.Time) time.Time {
	if a.After(b) {
		return a
	}

	return b
}

package rediscache

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9/auth"
	"github.com/relychan/gocache/cache/remotecache"
)

// Delay before trying again if credentials expired and can not be renewed.
const credentialsRetryDelay = 5 * time.Second

var _ auth.ContextStreamingCredentialsProvider = (*credentialsStream)(nil)

// credentialsStream notifies open connections of new credentials, so go-redis authenticates them again.
// The timer runs only while there are connections, so it stops when the client is closed.
type credentialsStream struct {
	cache  *remotecache.CredentialsCache
	logger *slog.Logger

	mu        sync.Mutex
	listeners map[auth.CredentialsListener]string // password that each connection was notified of
	timer     *time.Timer
}

// Subscribe returns the current credentials and registers the connection for new credentials.
func (cs *credentialsStream) Subscribe(
	listener auth.CredentialsListener,
) (auth.Credentials, auth.UnsubscribeFunc, error) {
	return cs.SubscribeWithContext(context.Background(), listener)
}

// SubscribeWithContext is similar to Subscribe, but stops waiting for credentials when the context is done.
func (cs *credentialsStream) SubscribeWithContext(
	ctx context.Context,
	listener auth.CredentialsListener,
) (auth.Credentials, auth.UnsubscribeFunc, error) {
	credentials, refreshAt, err := cs.cache.Get(ctx)
	if err != nil {
		return nil, nil, err
	}

	cs.mu.Lock()
	defer cs.mu.Unlock()

	if cs.listeners == nil {
		cs.listeners = map[auth.CredentialsListener]string{}
	}

	cs.listeners[listener] = credentials.Password

	if cs.timer == nil && !refreshAt.IsZero() {
		cs.timer = time.AfterFunc(time.Until(refreshAt), cs.refresh)
	}

	unsubscribe := func() error {
		cs.unsubscribe(listener)

		return nil
	}

	return auth.NewBasicCredentials(credentials.Username, credentials.Password), unsubscribe, nil
}

func (cs *credentialsStream) unsubscribe(listener auth.CredentialsListener) {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	delete(cs.listeners, listener)

	if len(cs.listeners) == 0 && cs.timer != nil {
		cs.timer.Stop()
		cs.timer = nil
	}
}

// refresh sends new credentials to connections that do not have them, and schedules the next call.
func (cs *credentialsStream) refresh() {
	credentials, refreshAt, err := cs.cache.Get(context.Background())
	if err != nil {
		// Do not close connections, because some servers keep them open after the credentials expire.
		cs.logger.Warn("failed to renew redis credentials", slog.Any("error", err))
		cs.schedule(time.Now().Add(credentialsRetryDelay))

		return
	}

	cs.schedule(refreshAt)

	result := auth.NewBasicCredentials(credentials.Username, credentials.Password)

	// Listeners are called without the lock because they may unsubscribe.
	for _, listener := range cs.takeOutdated(credentials.Password) {
		listener.OnNext(result)
	}
}

func (cs *credentialsStream) schedule(refreshAt time.Time) {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	switch {
	case cs.timer == nil:
		// All connections were closed.
	case refreshAt.IsZero():
		cs.timer = nil
	default:
		cs.timer.Reset(time.Until(refreshAt))
	}
}

// takeOutdated returns connections that use another password, and marks them as updated.
func (cs *credentialsStream) takeOutdated(password string) []auth.CredentialsListener {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	var outdated []auth.CredentialsListener

	for listener, current := range cs.listeners {
		if current != password {
			cs.listeners[listener] = password
			outdated = append(outdated, listener)
		}
	}

	return outdated
}

package valkeycache

import (
	"context"
	"sync"
	"time"

	"github.com/valkey-io/valkey-go"
)

// Calls fail immediately during this delay after a failed attempt to connect.
const reconnectDelay = time.Second

// connector creates the client on demand, because valkey-go requires a reachable server to create the client.
// The client reconnects by itself after it is created.
type connector struct {
	connect func() (valkey.Client, error)

	mu      sync.Mutex
	client  valkey.Client
	closed  bool
	attempt chan struct{} // closed when the running attempt finishes, nil if there is none
	err     error         // error of the last attempt
	retryAt time.Time
}

// get returns the client, or waits for one shared attempt to connect until the context is done.
func (c *connector) get(ctx context.Context) (valkey.Client, error) {
	client, attempt, err := c.start()
	if attempt == nil {
		return client, err
	}

	select {
	case <-attempt:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.client == nil {
		return nil, c.err
	}

	return c.client, nil
}

// start returns the client if it is connected, the running attempt, or the error if it is too early to retry.
func (c *connector) start() (valkey.Client, <-chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch {
	case c.closed:
		return nil, nil, valkey.ErrClosing
	case c.client != nil:
		return c.client, nil, nil
	case c.attempt != nil:
		return nil, c.attempt, nil
	case time.Now().Before(c.retryAt):
		return nil, nil, c.err
	default:
		c.attempt = make(chan struct{})

		go c.run(c.attempt)

		return nil, c.attempt, nil
	}
}

func (c *connector) run(attempt chan struct{}) {
	client, err := c.connect()

	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(attempt)

	c.attempt = nil

	switch {
	case err != nil:
		c.err = err
		c.retryAt = time.Now().Add(reconnectDelay)
	case c.closed:
		c.err = valkey.ErrClosing

		client.Close()
	default:
		c.client = client
	}
}

func (c *connector) close() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.closed = true

	if c.client != nil {
		c.client.Close()
	}
}

package gocache

import "time"

// SetOptions holds the resolved options of a Set call.
type SetOptions struct {
	// Time-to-live of the item. The item does not expire if it is zero or negative.
	TTL time.Duration
}

// SetOption customizes a Set call.
type SetOption func(*SetOptions)

// WithTTL overrides the default time-to-live of the store for this item.
// The item does not expire if it is zero or negative.
// Stores may round it up to their precision, which is 1 millisecond in remote stores.
func WithTTL(ttl time.Duration) SetOption {
	return func(o *SetOptions) {
		o.TTL = ttl
	}
}

// NewSetOptions resolves options of a Set call. Cache stores call it with their default time-to-live.
func NewSetOptions(defaultTTL time.Duration, opts ...SetOption) SetOptions {
	result := SetOptions{TTL: defaultTTL}

	for _, opt := range opts {
		opt(&result)
	}

	return result
}

// DeleteOptions holds the resolved options of a Delete call.
type DeleteOptions struct {
	// Prefix is true if every key that starts with the given key is deleted.
	Prefix bool
}

// DeleteOption customizes a Delete call.
type DeleteOption func(*DeleteOptions)

// WithPrefix deletes every key that starts with the given key, including the key itself.
// An empty key matches all keys. It scans all keys of the store, so it is much slower than deleting a single key.
// Values that are written while it is running may remain.
func WithPrefix() DeleteOption {
	return func(o *DeleteOptions) {
		o.Prefix = true
	}
}

// NewDeleteOptions resolves options of a Delete call.
func NewDeleteOptions(opts ...DeleteOption) DeleteOptions {
	var result DeleteOptions

	for _, opt := range opts {
		opt(&result)
	}

	return result
}

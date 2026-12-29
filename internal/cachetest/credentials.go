package cachetest

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/remotecache"
)

const tokenPrefix = "token-"

// TestTokenRenewal verifies that the store authenticates its open connections again when tokens are renewed.
// The size of the connection pool should be 1.
func TestTokenRenewal(
	t *testing.T,
	newCache func(address string, provider remotecache.CredentialsProvider) gocache.Cache[string],
) {
	t.Helper()

	redis := miniredis.RunT(t)

	var (
		mu     sync.Mutex
		tokens []string
	)

	// Accept every token and record them, both in AUTH and HELLO.
	redis.Server().SetPreHook(func(peer *server.Peer, cmd string, args ...string) bool {
		index := slices.IndexFunc(
			args,
			func(arg string) bool { return strings.HasPrefix(arg, tokenPrefix) },
		)
		if index < 1 || args[index-1] != "user" {
			return false
		}

		mu.Lock()
		defer mu.Unlock()

		tokens = append(tokens, cmd+" "+args[index])

		if cmd == "AUTH" {
			peer.WriteOK()

			return true
		}

		return false
	})

	var count atomic.Int64

	cache := newCache(redis.Addr(), remotecache.CredentialsProviderFunc(
		func(context.Context) (remotecache.Credentials, error) {
			token := tokenPrefix + strconv.FormatInt(count.Add(1), 10)
			// New connections must use the latest token.
			redis.RequireUserAuth("user", token)

			return remotecache.Credentials{
				Username:  "user",
				Password:  token,
				ExpiresAt: time.Now().Add(2 * time.Second),
			}, nil
		},
	))

	ctx := context.Background()

	for start := time.Now(); time.Since(start) < 10*time.Second; time.Sleep(20 * time.Millisecond) {
		_, err := cache.Set(ctx, "a", "1")
		if err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		renewed := slices.ContainsFunc(tokens, func(token string) bool {
			return strings.HasPrefix(token, "AUTH ") && token != "AUTH "+tokenPrefix+"1"
		})
		mu.Unlock()

		if renewed {
			return
		}
	}

	mu.Lock()
	defer mu.Unlock()

	t.Fatalf("connections were not authenticated again, got %v", tokens)
}

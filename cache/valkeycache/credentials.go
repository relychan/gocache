package valkeycache

import (
	"context"
	"time"

	"github.com/relychan/gocache/cache/remotecache"
	"github.com/valkey-io/valkey-go"
)

// newAuthCredentialsFn returns the function that valkey-go calls for each new connection,
// and again at RefreshAfter to authenticate the open connection with new credentials.
func newAuthCredentialsFn(
	credentials *remotecache.CredentialsCache,
	timeout time.Duration,
) func(valkey.AuthCredentialsContext) (valkey.AuthCredentials, error) {
	return func(valkey.AuthCredentialsContext) (valkey.AuthCredentials, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		current, refreshAt, err := credentials.Get(ctx)
		if err != nil {
			return valkey.AuthCredentials{}, err
		}

		return valkey.AuthCredentials{
			Username:     current.Username,
			Password:     current.Password,
			RefreshAfter: refreshAt,
		}, nil
	}
}

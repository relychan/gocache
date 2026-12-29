package cloudauth

import (
	"context"
	"fmt"

	"github.com/relychan/gocache/cache/remotecache"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	gcpScope           = "https://www.googleapis.com/auth/cloud-platform"
	gcpDefaultUsername = "default"
)

// gcpProvider uses OAuth 2.0 access tokens of Google Cloud as passwords.
//
//   - https://cloud.google.com/memorystore/docs/valkey/about-iam-auth
//   - https://cloud.google.com/memorystore/docs/cluster/about-iam-auth
type gcpProvider struct {
	tokens   oauth2.TokenSource
	username string
}

func newGCPProvider(ctx context.Context, username string) (*gcpProvider, error) {
	// The token source keeps the context, so it must not be canceled after the store is created.
	credentials, err := google.FindDefaultCredentials(context.WithoutCancel(ctx), gcpScope)
	if err != nil {
		return nil, fmt.Errorf("failed to find google cloud credentials: %w", err)
	}

	if username == "" {
		username = gcpDefaultUsername
	}

	return &gcpProvider{tokens: credentials.TokenSource, username: username}, nil
}

// GetCredentials returns the current access token.
func (gp *gcpProvider) GetCredentials(context.Context) (remotecache.Credentials, error) {
	token, err := gp.tokens.Token()
	if err != nil {
		return remotecache.Credentials{}, fmt.Errorf(
			"failed to get the google cloud access token: %w",
			err,
		)
	}

	return remotecache.Credentials{
		Username:  gp.username,
		Password:  token.AccessToken,
		ExpiresAt: token.Expiry,
	}, nil
}

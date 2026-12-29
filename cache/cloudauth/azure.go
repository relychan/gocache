package cloudauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/hasura/goenvconf"
	"github.com/relychan/gocache/cache/remotecache"
)

const azureScope = "https://redis.azure.com/.default"

var errObjectIDNotFound = errors.New(
	"the azure token does not have an object ID, set username to the object ID of the identity",
)

// azureProvider uses Microsoft Entra tokens as passwords, and the object ID of the identity as the username.
//
//   - https://learn.microsoft.com/en-us/azure/redis/entra-for-authentication
type azureProvider struct {
	credential azcore.TokenCredential
	username   string
}

func newAzureProvider(
	conf remotecache.CacheAzureAuthConfig,
	username string,
	getEnv goenvconf.GetEnvFunc,
) (*azureProvider, error) {
	clientID, err := getString(conf.ManagedIdentityClientID, getEnv)
	if err != nil {
		return nil, fmt.Errorf("auth.azure.managedIdentityClientId: %w", err)
	}

	var credential azcore.TokenCredential

	if clientID == "" {
		credential, err = azidentity.NewDefaultAzureCredential(nil)
	} else {
		credential, err = azidentity.NewManagedIdentityCredential(
			&azidentity.ManagedIdentityCredentialOptions{ID: azidentity.ClientID(clientID)},
		)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to create the azure credential: %w", err)
	}

	return &azureProvider{credential: credential, username: username}, nil
}

// GetCredentials returns the current access token.
func (ap *azureProvider) GetCredentials(ctx context.Context) (remotecache.Credentials, error) {
	token, err := ap.credential.GetToken(
		ctx,
		policy.TokenRequestOptions{Scopes: []string{azureScope}},
	)
	if err != nil {
		return remotecache.Credentials{}, fmt.Errorf("failed to get the azure token: %w", err)
	}

	username := ap.username
	if username == "" {
		username, err = objectIDFromToken(token.Token)
		if err != nil {
			return remotecache.Credentials{}, err
		}
	}

	return remotecache.Credentials{
		Username:  username,
		Password:  token.Token,
		ExpiresAt: token.ExpiresOn,
	}, nil
}

// objectIDFromToken reads the oid claim. The signature is not verified because only the server relies on it.
func objectIDFromToken(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errObjectIDNotFound
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", errObjectIDNotFound
	}

	var claims struct {
		ObjectID string `json:"oid"`
	}

	err = json.Unmarshal(payload, &claims)
	if err != nil || claims.ObjectID == "" {
		return "", errObjectIDNotFound
	}

	return claims.ObjectID, nil
}

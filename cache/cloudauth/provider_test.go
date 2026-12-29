package cloudauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/hasura/goenvconf"
	"github.com/relychan/gocache/cache/remotecache"
)

func serverConfig(username string, auth remotecache.CacheAuthConfig) remotecache.ServerConfig {
	user := goenvconf.NewEnvStringValue(username)

	return remotecache.ServerConfig{
		Addresses: goenvconf.NewEnvStringSliceValue([]string{"a:1"}),
		KeyPrefix: "a",
		Username:  &user,
		TLS:       &remotecache.CacheTLSConfig{},
		Auth:      &auth,
	}
}

func TestAWS(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRET")
	t.Setenv("AWS_SESSION_TOKEN", "SESSION")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "none"))

	region := goenvconf.NewEnvStringValue("eu-west-1")

	for name, tc := range map[string]struct {
		conf         remotecache.CacheAWSAuthConfig
		scope        string
		resourceType string
	}{
		"elasticache": {remotecache.CacheAWSAuthConfig{}, "/us-east-1/elasticache/aws4_request", ""},
		"serverless":  {remotecache.CacheAWSAuthConfig{Serverless: true}, "/us-east-1/elasticache/aws4_request", "ServerlessCache"},
		"memorydb": {
			remotecache.CacheAWSAuthConfig{Service: remotecache.CacheAWSMemoryDB, Region: &region},
			"/eu-west-1/memorydb/aws4_request", "",
		},
	} {
		tc.conf.CacheName = goenvconf.NewEnvStringValue("My-Cache")

		provider, err := NewCredentialsProvider(
			t.Context(), serverConfig("user", remotecache.CacheAuthConfig{AWS: &tc.conf}), nil,
		)
		if err != nil {
			t.Fatalf("%s: %s", name, err)
		}

		credentials, err := provider.GetCredentials(t.Context())
		if err != nil {
			t.Fatalf("%s: %s", name, err)
		}

		rawQuery, ok := strings.CutPrefix(credentials.Password, "my-cache/?")
		if !ok || credentials.Username != "user" {
			t.Errorf("%s: unexpected credentials %+v", name, credentials)
		}

		query, err := url.ParseQuery(rawQuery)
		if err != nil {
			t.Fatal(err)
		}

		for key, want := range map[string]string{
			"Action": "connect", "User": "user", "ResourceType": tc.resourceType, "X-Amz-Expires": "900",
			"X-Amz-SignedHeaders": "host", "X-Amz-Security-Token": "SESSION", "X-Amz-Algorithm": "AWS4-HMAC-SHA256",
		} {
			if got := query.Get(key); got != want {
				t.Errorf("%s: %s: got %q, want %q", name, key, got, want)
			}
		}

		if !strings.HasSuffix(query.Get("X-Amz-Credential"), tc.scope) ||
			len(query.Get("X-Amz-Signature")) != 64 {
			t.Errorf("%s: invalid signature in %s", name, credentials.Password)
		}

		if left := time.Until(
			credentials.ExpiresAt,
		); left < 14*time.Minute ||
			left > 15*time.Minute {
			t.Errorf("%s: expires in %s", name, left)
		}
	}
}

func TestGCP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"token","token_type":"Bearer","expires_in":3600}`))
	}))
	defer server.Close()

	// Exchange a token of an external account, because its endpoint is configurable.
	dir := t.TempDir()
	subject := filepath.Join(dir, "subject")
	file := filepath.Join(dir, "credentials.json")

	data, err := json.Marshal(map[string]any{
		"type":               "external_account",
		"audience":           "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/a/providers/b",
		"subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
		"token_url":          server.URL,
		"credential_source":  map[string]string{"file": subject},
	})
	if err != nil {
		t.Fatal(err)
	}

	for path, content := range map[string][]byte{subject: []byte("jwt"), file: data} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", file)

	for username, want := range map[string]string{"": "default", "a@example.com": "a@example.com"} {
		ctx, cancel := context.WithCancel(t.Context())

		provider, err := NewCredentialsProvider(
			ctx,
			serverConfig(username, remotecache.CacheAuthConfig{
				GCP: &remotecache.CacheGCPAuthConfig{},
			}),
			nil,
		)
		if err != nil {
			t.Fatal(err)
		}

		// Tokens are still needed after the context of the constructor is done.
		cancel()

		credentials, err := provider.GetCredentials(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if credentials.Username != want || credentials.Password != "token" ||
			time.Until(credentials.ExpiresAt) < 50*time.Minute {
			t.Errorf("unexpected credentials: %+v", credentials)
		}
	}
}

type fakeAzureCredential string

func (fc fakeAzureCredential) GetToken(
	_ context.Context,
	options policy.TokenRequestOptions,
) (azcore.AccessToken, error) {
	if len(options.Scopes) != 1 || options.Scopes[0] != "https://redis.azure.com/.default" {
		return azcore.AccessToken{}, errors.New("unexpected scope")
	}

	return azcore.AccessToken{Token: string(fc), ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func TestAzure(t *testing.T) {
	token := func(claims string) fakeAzureCredential {
		return fakeAzureCredential(
			"e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".sig",
		)
	}

	for name, tc := range map[string]struct {
		provider azureProvider
		username string
		err      error
	}{
		"object ID":  {azureProvider{credential: token(`{"oid":"id"}`)}, "id", nil},
		"username":   {azureProvider{credential: fakeAzureCredential("opaque"), username: "custom"}, "custom", nil},
		"no claim":   {azureProvider{credential: token(`{}`)}, "", errObjectIDNotFound},
		"not a JWT":  {azureProvider{credential: fakeAzureCredential("opaque")}, "", errObjectIDNotFound},
		"not base64": {azureProvider{credential: fakeAzureCredential("a.*.c")}, "", errObjectIDNotFound},
	} {
		credentials, err := tc.provider.GetCredentials(t.Context())
		if !errors.Is(err, tc.err) || credentials.Username != tc.username {
			t.Errorf("%s: got (%+v, %v)", name, credentials, err)
		}
	}

	clientID := goenvconf.NewEnvStringValue("id")
	for _, conf := range []remotecache.CacheAzureAuthConfig{{}, {ManagedIdentityClientID: &clientID}} {
		_, err := NewCredentialsProvider(
			t.Context(),
			serverConfig("", remotecache.CacheAuthConfig{Azure: &conf}),
			nil,
		)
		if err != nil {
			t.Error(err)
		}
	}
}

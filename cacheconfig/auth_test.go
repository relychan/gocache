package cacheconfig

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pb33f/go-yaml"
	"github.com/relychan/gocache/cache/rediscache"
	"github.com/relychan/gocache/cache/remotecache"
	"github.com/relychan/gocache/cache/valkeycache"
)

func TestCacheConfig_Auth(t *testing.T) {
	// Tokens can not be requested because the file does not exist.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "none"))

	for _, cacheType := range []string{"redis", "valkey"} {
		for _, auth := range []string{`{"gcp":{}}`, `{"azure":{}}`, `{"aws":{"cacheName":{"value":"a"},"serverless":true}}`} {
			// JSON is also valid YAML.
			input := `{"type":"` + cacheType + `","addresses":{"value":["a:1"]},"username":{"value":"u"},` +
				`"keyPrefix":"a","tls":{},"auth":` + auth + `}`

			var fromJSON, fromYAML, decoded CacheConfig
			if err := json.Unmarshal([]byte(input), &fromJSON); err != nil {
				t.Fatal(err)
			}

			if err := yaml.Unmarshal([]byte(input), &fromYAML); err != nil {
				t.Fatal(err)
			}

			output, err := yaml.Marshal(fromYAML)
			if err != nil {
				t.Fatal(err)
			}

			if err := yaml.Unmarshal(output, &decoded); err != nil {
				t.Fatal(err)
			}

			if err := decoded.Validate(); err != nil || !decoded.Equal(fromJSON) || !decoded.Equal(fromYAML) {
				t.Errorf("%s: %v\n%s", input, err, output)
			}
		}

		var config CacheConfig

		err := json.Unmarshal([]byte(`{"type":"`+cacheType+`","addresses":{"value":["a:1"]},"keyPrefix":"a","auth":{"gcp":{}}}`), &config)
		if err != nil {
			t.Fatal(err)
		}

		// The provider is created from the config, so the error is about the missing file.
		_, err = NewCacheFromConfig(context.Background(), config, Options[string]{})
		if err == nil || !strings.Contains(err.Error(), "failed to find google cloud credentials") {
			t.Errorf("%s: got %v, want a credentials error", cacheType, err)
		}
	}
}

func TestCacheConfig_AuthValidation(t *testing.T) {
	server := remotecache.ServerConfig{KeyPrefix: "a", Auth: &remotecache.CacheAuthConfig{}}
	server.Addresses.Value = []string{"a:1"}

	for _, config := range []interface{ Validate() error }{
		rediscache.RedisCacheConfig{ServerConfig: server},
		valkeycache.ValkeyCacheConfig{ServerConfig: server},
	} {
		if err := config.Validate(); !errors.Is(err, remotecache.ErrInvalidAuth) {
			t.Errorf("got %v, want ErrInvalidAuth", err)
		}
	}
}

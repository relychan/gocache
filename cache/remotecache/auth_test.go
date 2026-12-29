package remotecache

import (
	"context"
	"errors"
	"testing"

	"github.com/hasura/goenvconf"
)

func TestServerConfig_ValidateAuth(t *testing.T) {
	name := goenvconf.NewEnvStringValue("name")
	aws := func(update func(*CacheAWSAuthConfig)) *CacheAuthConfig {
		conf := &CacheAWSAuthConfig{CacheName: name}
		if update != nil {
			update(conf)
		}

		return &CacheAuthConfig{AWS: conf}
	}

	for title, tc := range map[string]struct {
		update func(*ServerConfig)
		want   error
	}{
		"aws":      {func(c *ServerConfig) { c.Auth = aws(nil) }, nil},
		"gcp":      {func(c *ServerConfig) { c.Auth, c.TLS = &CacheAuthConfig{GCP: &CacheGCPAuthConfig{}}, nil }, nil},
		"azure":    {func(c *ServerConfig) { c.Auth = &CacheAuthConfig{Azure: &CacheAzureAuthConfig{}} }, nil},
		"none":     {func(c *ServerConfig) { c.Auth = &CacheAuthConfig{} }, ErrInvalidAuth},
		"no tls":   {func(c *ServerConfig) { c.Auth, c.TLS = aws(nil), nil }, ErrInvalidAuth},
		"no user":  {func(c *ServerConfig) { c.Auth, c.Username = aws(nil), nil }, ErrInvalidAuth},
		"password": {func(c *ServerConfig) { c.Auth, c.Password = aws(nil), &name }, ErrInvalidAuth},
		"no name":  {func(c *ServerConfig) { c.Auth = &CacheAuthConfig{AWS: &CacheAWSAuthConfig{}} }, ErrInvalidAuth},
		"service":  {func(c *ServerConfig) { c.Auth = aws(func(a *CacheAWSAuthConfig) { a.Service = "s3" }) }, ErrInvalidAuth},
		"serverless": {func(c *ServerConfig) {
			c.Auth = aws(func(a *CacheAWSAuthConfig) { a.Service, a.Serverless = CacheAWSMemoryDB, true })
		}, ErrInvalidAuth},
		"two providers": {func(c *ServerConfig) {
			c.Auth = aws(nil)
			c.Auth.GCP = &CacheGCPAuthConfig{}
		}, ErrInvalidAuth},
		"sentinel": {func(c *ServerConfig) {
			c.Auth, c.Sentinel = aws(nil), &CacheSentinelConfig{MasterName: "a"}
		}, ErrCredentialsProviderWithSentinel},
	} {
		conf := validConfig("a:1")
		conf.Username = &name
		conf.TLS = &CacheTLSConfig{}
		tc.update(&conf)

		if err := conf.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", title, err, tc.want)
		}
	}
}

func TestServerConfig_NewCredentialsCache(t *testing.T) {
	password := goenvconf.NewEnvStringValue("secret")
	provider := CredentialsProviderFunc(
		func(context.Context) (Credentials, error) { return Credentials{}, nil },
	)

	for title, tc := range map[string]struct {
		conf     ServerConfig
		provider CredentialsProvider
		created  bool
		want     error
	}{
		"static":            {ServerConfig{}, nil, false, nil},
		"provider":          {ServerConfig{}, provider, true, nil},
		"password priority": {ServerConfig{Password: &password}, provider, false, nil},
		"missing provider":  {ServerConfig{Auth: &CacheAuthConfig{}}, nil, false, ErrCredentialsProviderRequired},
		"sentinel":          {ServerConfig{Sentinel: &CacheSentinelConfig{}}, provider, false, ErrCredentialsProviderWithSentinel},
	} {
		cache, err := tc.conf.NewCredentialsCache(tc.provider)
		if !errors.Is(err, tc.want) || (cache != nil) != tc.created {
			t.Errorf("%s: got (%v, %v)", title, cache, err)
		}
	}
}

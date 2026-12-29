package remotecache

import (
	"encoding/base64"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/hasura/goenvconf"
	"github.com/relychan/goutils"
)

func validConfig(addresses ...string) ServerConfig {
	return ServerConfig{Addresses: goenvconf.NewEnvStringSliceValue(addresses), KeyPrefix: "test"}
}

func TestServerConfig_Validate(t *testing.T) {
	testCases := map[string]struct {
		update func(*ServerConfig)
		want   error
	}{
		"valid":           {func(*ServerConfig) {}, nil},
		"no address":      {func(c *ServerConfig) { c.Addresses = goenvconf.EnvStringSlice{} }, ErrAddressRequired},
		"no prefix":       {func(c *ServerConfig) { c.KeyPrefix = "" }, ErrKeyPrefixRequired},
		"negative db":     {func(c *ServerConfig) { c.DB = -1 }, ErrInvalidDatabase},
		"no master name":  {func(c *ServerConfig) { c.Sentinel = &CacheSentinelConfig{} }, ErrSentinelMasterNameRequired},
		"both topologies": {func(c *ServerConfig) { c.Cluster, c.Sentinel = true, &CacheSentinelConfig{MasterName: "a"} }, ErrSentinelWithCluster},
	}

	for name, tc := range testCases {
		conf := validConfig("a:1")
		tc.update(&conf)

		if err := conf.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", name, err, tc.want)
		}
	}
}

func TestServerConfig_Resolve(t *testing.T) {
	env := map[string]string{"ADDRESSES": "a:1, b:2", "PASSWORD": "secret", "EMPTY": " "}
	getEnv := func(name string) (string, error) { return env[name], nil }

	conf := validConfig()
	conf.Addresses = goenvconf.NewEnvStringSliceVariable("ADDRESSES")
	password := goenvconf.NewEnvStringVariable("PASSWORD")
	conf.Password = &password

	server, err := conf.Resolve(getEnv)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(server.Addresses, []string{"a:1", "b:2"}) || server.Mode != ModeCluster ||
		server.Credentials.Password != "secret" || server.TLS != nil {
		t.Errorf("unexpected server: %+v", server)
	}

	conf.Sentinel = &CacheSentinelConfig{MasterName: "primary", Password: &password}

	server, err = conf.Resolve(getEnv)
	if err != nil || server.Mode != ModeSentinel || server.SentinelCredentials.Password != "secret" {
		t.Errorf("unexpected sentinel server: %+v, %v", server, err)
	}

	conf.Addresses = goenvconf.NewEnvStringSliceVariable("EMPTY")
	if _, err = conf.Resolve(getEnv); !errors.Is(err, ErrAddressRequired) {
		t.Errorf("empty addresses: got %v, want ErrAddressRequired", err)
	}
}

func TestServerConfig_Durations(t *testing.T) {
	for input, want := range map[time.Duration]time.Duration{
		-1:                     0,
		0:                      0,
		time.Microsecond:       time.Millisecond,
		time.Minute:            time.Minute,
		1500 * time.Nanosecond: time.Millisecond,
	} {
		if got := (ServerConfig{TTL: goutils.Duration(input)}).GetTTL(); got != want {
			t.Errorf("GetTTL() with %s: got %s, want %s", input, got, want)
		}
	}

	if got := (ServerConfig{}).GetDialTimeout(); got != 5*time.Second {
		t.Errorf("GetDialTimeout(): got %s, want 5s", got)
	}
}

func TestTLSConfig_LoadErrors(t *testing.T) {
	value := func(s string) *goenvconf.EnvString {
		result := goenvconf.NewEnvStringValue(s)

		return &result
	}
	notPEM := value(base64.StdEncoding.EncodeToString([]byte("x")))

	for name, tc := range map[string]struct {
		conf CacheTLSConfig
		want error
	}{
		"both PEM and file": {CacheTLSConfig{CAPem: notPEM, CAFile: value("a")}, errPEMAndFile},
		"invalid CA":        {CacheTLSConfig{CAPem: notPEM}, errInvalidCertificate},
		"missing key":       {CacheTLSConfig{CertPem: notPEM}, errIncompleteKeyPair},
	} {
		if _, err := tc.conf.Load(goenvconf.GetOSEnv); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", name, err, tc.want)
		}
	}
}

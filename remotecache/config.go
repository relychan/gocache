// Package remotecache holds the configuration and encoding shared by stores that keep values in a remote server.
package remotecache

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hasura/goenvconf"
	"github.com/relychan/goutils"
)

// keySeparator is placed between the key prefix and the key.
const keySeparator = ":"

var (
	// ErrAddressRequired occurs when no server address is configured.
	ErrAddressRequired = errors.New("at least one server address is required")
	// ErrKeyPrefixRequired occurs when the key prefix is empty.
	ErrKeyPrefixRequired = errors.New("keyPrefix is required")
	// ErrInvalidDatabase occurs when the database index is negative.
	ErrInvalidDatabase = errors.New("db must not be negative")
	// ErrSentinelMasterNameRequired occurs when sentinel is configured without the master name.
	ErrSentinelMasterNameRequired = errors.New("sentinel.masterName is required")
	// ErrSentinelWithCluster occurs when both sentinel and cluster are enabled.
	ErrSentinelWithCluster = errors.New("sentinel and cluster can not be enabled together")
)

// Mode represents the topology of the remote server.
type Mode int

const (
	// ModeStandalone is a single server.
	ModeStandalone Mode = iota
	// ModeCluster is a cluster of sharded servers.
	ModeCluster
	// ModeSentinel is a primary server that is discovered through sentinels.
	ModeSentinel
)

// ServerConfig represents the common configurations to connect to a remote cache server.
type ServerConfig struct {
	// Addresses in the host:port format. Use one address for a standalone server, the seed nodes of a cluster,
	// or the sentinel nodes if sentinel is configured. More than one address without sentinel enables the cluster mode.
	Addresses goenvconf.EnvStringSlice `json:"addresses" yaml:"addresses"`
	// Username to authenticate with the server.
	Username *goenvconf.EnvString `json:"username,omitempty" yaml:"username,omitempty"`
	// Password to authenticate with the server.
	Password *goenvconf.EnvString `json:"password,omitempty" yaml:"password,omitempty"`
	// Authenticate with short-lived tokens of a cloud provider instead of a password.
	Auth *CacheAuthConfig `json:"auth,omitempty" yaml:"auth,omitempty"`
	// Index of the database to be selected after connecting.
	DB int `json:"db,omitempty" jsonschema:"minimum=0,default=0" yaml:"db,omitempty"`
	// Name of the client connection that is displayed on the server.
	ClientName string `json:"clientName,omitempty" yaml:"clientName,omitempty"`
	// Enable the cluster mode even if there is only one address, such as a configuration endpoint.
	Cluster bool `json:"cluster,omitempty" yaml:"cluster,omitempty"`
	// Discover the primary server through sentinels.
	Sentinel *CacheSentinelConfig `json:"sentinel,omitempty" yaml:"sentinel,omitempty"`
	// TLS configurations. TLS is enabled if this field is present, even if it is an empty object.
	TLS *CacheTLSConfig `json:"tls,omitempty" yaml:"tls,omitempty"`
	// Prefix of all keys, separated from the key by a colon. Clear removes every key with this prefix,
	// so it must be unique for each cache that shares the same database.
	KeyPrefix string `json:"keyPrefix" jsonschema:"minLength=1" yaml:"keyPrefix"`
	// Time-to-live of cache items, counted from the last write. Items do not expire if it is zero or negative.
	TTL goutils.Duration `json:"ttl,omitempty" yaml:"ttl,omitempty"`
	// Timeout for establishing new connections. Defaults to 5 seconds.
	DialTimeout goutils.Duration `json:"dialTimeout,omitempty" jsonschema:"default=5s" yaml:"dialTimeout,omitempty"`
	// Timeout for each Get, Set and Delete call, including retries. Defaults to 1 second.
	OperationTimeout goutils.Duration `json:"operationTimeout,omitempty" jsonschema:"default=1s" yaml:"operationTimeout,omitempty"`
	// Start even if the server is unreachable, and connect when it is available. Invalid configs still fail.
	LazyConnect bool `json:"lazyConnect,omitempty" yaml:"lazyConnect,omitempty"`
}

// CacheSentinelConfig represents configurations to discover the primary server through sentinels.
type CacheSentinelConfig struct {
	// Name of the primary server that is monitored by sentinels.
	MasterName string `json:"masterName" yaml:"masterName"`
	// Username to authenticate with sentinels.
	Username *goenvconf.EnvString `json:"username,omitempty" yaml:"username,omitempty"`
	// Password to authenticate with sentinels.
	Password *goenvconf.EnvString `json:"password,omitempty" yaml:"password,omitempty"`
}

// Validate checks if the config is valid. It does not evaluate environment variables.
func (sc ServerConfig) Validate() error {
	if sc.Addresses.IsZero() {
		return ErrAddressRequired
	}

	if sc.KeyPrefix == "" {
		return ErrKeyPrefixRequired
	}

	if sc.DB < 0 {
		return ErrInvalidDatabase
	}

	if sc.Sentinel != nil {
		if sc.Cluster {
			return ErrSentinelWithCluster
		}

		if sc.Sentinel.MasterName == "" {
			return ErrSentinelMasterNameRequired
		}
	}

	return sc.validateAuth()
}

// GetTTL returns the time-to-live, rounded up to a millisecond which is the smallest unit that servers support.
// It returns 0 if items do not expire.
func (sc ServerConfig) GetTTL() time.Duration {
	ttl := time.Duration(sc.TTL)
	if ttl <= 0 {
		return 0
	}

	if truncated := ttl.Truncate(time.Millisecond); truncated != ttl {
		return truncated + time.Millisecond
	}

	return ttl
}

// GetDialTimeout returns the dial timeout. Defaults to 5 seconds.
func (sc ServerConfig) GetDialTimeout() time.Duration {
	if sc.DialTimeout <= 0 {
		return 5 * time.Second
	}

	return time.Duration(sc.DialTimeout)
}

// GetOperationTimeout returns the timeout of each operation. Defaults to 1 second.
func (sc ServerConfig) GetOperationTimeout() time.Duration {
	if sc.OperationTimeout <= 0 {
		return time.Second
	}

	return time.Duration(sc.OperationTimeout)
}

// Resolve validates the config, evaluates environment variables and loads certificates.
// Variables are read from the process environment if getEnv is nil.
func (sc ServerConfig) Resolve(getEnv goenvconf.GetEnvFunc) (*Server, error) {
	err := sc.Validate()
	if err != nil {
		return nil, err
	}

	if getEnv == nil {
		getEnv = goenvconf.GetOSEnv
	}

	result := &Server{Mode: ModeStandalone}

	addresses, err := sc.Addresses.GetCustom(getEnv)
	if err != nil {
		return nil, fmt.Errorf("addresses: %w", err)
	}

	for _, address := range addresses {
		address = strings.TrimSpace(address)
		if address != "" {
			result.Addresses = append(result.Addresses, address)
		}
	}

	if len(result.Addresses) == 0 {
		return nil, ErrAddressRequired
	}

	result.Credentials, err = resolveCredentials(sc.Username, sc.Password, getEnv)
	if err != nil {
		return nil, err
	}

	switch {
	case sc.Sentinel != nil:
		result.Mode = ModeSentinel

		result.SentinelCredentials, err = resolveCredentials(
			sc.Sentinel.Username,
			sc.Sentinel.Password,
			getEnv,
		)
		if err != nil {
			return nil, fmt.Errorf("sentinel: %w", err)
		}
	case sc.Cluster || len(result.Addresses) > 1:
		result.Mode = ModeCluster
	default:
	}

	if sc.TLS != nil {
		result.TLS, err = sc.TLS.Load(getEnv)
		if err != nil {
			return nil, fmt.Errorf("tls: %w", err)
		}
	}

	return result, nil
}

// Keyspace maps cache keys to the keys of the remote server.
type Keyspace struct {
	prefix string
}

// NewKeyspace creates a keyspace from the key prefix.
func NewKeyspace(prefix string) Keyspace {
	return Keyspace{prefix: prefix + keySeparator}
}

// Key returns the key on the remote server.
func (ks Keyspace) Key(key string) string {
	return ks.prefix + key
}

// Pattern returns the glob-style pattern that matches all keys in the keyspace.
func (ks Keyspace) Pattern() string {
	return ks.PrefixPattern("")
}

// PrefixPattern returns the glob-style pattern that matches keys in the keyspace that start with the prefix.
func (ks Keyspace) PrefixPattern(prefix string) string {
	return globEscaper.Replace(ks.prefix+prefix) + "*"
}

var globEscaper = strings.NewReplacer(
	`\`, `\\`,
	`*`, `\*`,
	`?`, `\?`,
	`[`, `\[`,
	`]`, `\]`,
)

func resolveCredentials(
	username *goenvconf.EnvString,
	password *goenvconf.EnvString,
	getEnv goenvconf.GetEnvFunc,
) (Credentials, error) {
	var result Credentials

	var err error

	result.Username, err = resolveString(username, getEnv)
	if err != nil {
		return result, fmt.Errorf("username: %w", err)
	}

	result.Password, err = resolveString(password, getEnv)
	if err != nil {
		return result, fmt.Errorf("password: %w", err)
	}

	return result, nil
}

func resolveString(value *goenvconf.EnvString, getEnv goenvconf.GetEnvFunc) (string, error) {
	if value == nil || value.IsZero() {
		return "", nil
	}

	return value.GetCustom(getEnv)
}

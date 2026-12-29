package rediscache

import (
	"encoding/json"
	"errors"

	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/remotecache"
	"github.com/relychan/goutils"
)

var (
	errDatabaseWithCluster = errors.New("redis cluster supports the database 0 only")
	errInvalidPoolOption   = errors.New("pool options must not be negative")
)

// RedisCacheConfig represents configurations of the Redis cache store.
type RedisCacheConfig struct {
	remotecache.ServerConfig `yaml:",inline"`

	RedisPoolConfig `yaml:",inline"`
}

// RedisPoolConfig represents configurations of connections to each Redis node.
// Zero values fall back to defaults of the go-redis client.
type RedisPoolConfig struct {
	// Timeout for reading a command reply.
	ReadTimeout goutils.Duration `json:"readTimeout,omitempty" yaml:"readTimeout,omitempty"`
	// Timeout for writing a command.
	WriteTimeout goutils.Duration `json:"writeTimeout,omitempty" yaml:"writeTimeout,omitempty"`
	// Maximum number of retries before giving up.
	MaxRetries int `json:"maxRetries,omitempty" jsonschema:"minimum=0" yaml:"maxRetries,omitempty"`
	// Base number of connections in the pool.
	PoolSize int `json:"poolSize,omitempty" jsonschema:"minimum=0" yaml:"poolSize,omitempty"`
	// How long to wait for a connection if all connections are busy.
	PoolTimeout goutils.Duration `json:"poolTimeout,omitempty" yaml:"poolTimeout,omitempty"`
	// Minimum number of idle connections.
	MinIdleConns int `json:"minIdleConns,omitempty" jsonschema:"minimum=0" yaml:"minIdleConns,omitempty"`
	// Maximum number of idle connections.
	MaxIdleConns int `json:"maxIdleConns,omitempty" jsonschema:"minimum=0" yaml:"maxIdleConns,omitempty"`
	// Maximum number of connections allocated by the pool at a given time.
	MaxActiveConns int `json:"maxActiveConns,omitempty" jsonschema:"minimum=0" yaml:"maxActiveConns,omitempty"`
	// Close connections that are idle for longer than this duration.
	ConnMaxIdleTime goutils.Duration `json:"connMaxIdleTime,omitempty" yaml:"connMaxIdleTime,omitempty"`
	// Close connections that are older than this duration.
	ConnMaxLifetime goutils.Duration `json:"connMaxLifetime,omitempty" yaml:"connMaxLifetime,omitempty"`
}

type redisCacheConfigOutput struct {
	remotecache.ServerConfig `yaml:",inline"`

	RedisPoolConfig `yaml:",inline"`

	Type gocache.CacheType `json:"type" yaml:"type"`
}

var _ gocache.CacheConfig = (*RedisCacheConfig)(nil)

// Type returns the type of the cache store.
func (RedisCacheConfig) Type() gocache.CacheType {
	return CacheTypeRedis
}

// Validate checks if the config is valid. It does not evaluate environment variables.
func (rc RedisCacheConfig) Validate() error {
	err := rc.ServerConfig.Validate()
	if err != nil {
		return err
	}

	if rc.Cluster && rc.DB != 0 {
		return errDatabaseWithCluster
	}

	if min(rc.MaxRetries, rc.PoolSize, rc.MinIdleConns, rc.MaxIdleConns, rc.MaxActiveConns) < 0 {
		return errInvalidPoolOption
	}

	return nil
}

// MarshalJSON implements the json.Marshaler interface.
func (rc RedisCacheConfig) MarshalJSON() ([]byte, error) {
	return json.Marshal(rc.output())
}

// MarshalYAML implements the yaml.Marshaler interface.
func (rc RedisCacheConfig) MarshalYAML() (any, error) {
	return rc.output(), nil
}

func (rc RedisCacheConfig) output() redisCacheConfigOutput {
	return redisCacheConfigOutput{
		Type:            rc.Type(),
		ServerConfig:    rc.ServerConfig,
		RedisPoolConfig: rc.RedisPoolConfig,
	}
}

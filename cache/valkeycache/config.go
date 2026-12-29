package valkeycache

import (
	"encoding/json"
	"errors"

	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/remotecache"
	"github.com/relychan/goutils"
	"github.com/valkey-io/valkey-go"
)

var errInvalidPipelineMultiplex = errors.New("pipelineMultiplex must be between 0 and 8")

// ValkeyCacheConfig represents configurations of the Valkey cache store.
//
// Unlike Redis, Valkey 9 supports numbered databases in the cluster mode.
// The cluster-databases option of the server must be greater than the configured database.
type ValkeyCacheConfig struct {
	remotecache.ServerConfig `yaml:",inline"`

	ValkeyConnectionConfig `yaml:",inline"`
}

// ValkeyConnectionConfig represents configurations of connections to each Valkey node.
// The client sends concurrent commands through a few shared connections instead of a connection pool.
// Zero values fall back to defaults of the valkey-go client.
type ValkeyConnectionConfig struct {
	// Timeout for writing commands and waiting for replies on each connection.
	ConnWriteTimeout goutils.Duration `json:"connWriteTimeout,omitempty" yaml:"connWriteTimeout,omitempty"`
	// Close connections that are older than this duration.
	ConnLifetime goutils.Duration `json:"connLifetime,omitempty" yaml:"connLifetime,omitempty"`
	// Number of shared connections to each node, as a power of two. For example, 3 means 8 connections.
	PipelineMultiplex int `json:"pipelineMultiplex,omitempty" jsonschema:"minimum=0,maximum=8" yaml:"pipelineMultiplex,omitempty"`
}

type valkeyCacheConfigOutput struct {
	remotecache.ServerConfig `yaml:",inline"`

	ValkeyConnectionConfig `yaml:",inline"`

	Type gocache.CacheType `json:"type" yaml:"type"`
}

var _ gocache.CacheConfig = (*ValkeyCacheConfig)(nil)

// Type returns the type of the cache store.
func (ValkeyCacheConfig) Type() gocache.CacheType {
	return CacheTypeValkey
}

// Validate checks if the config is valid. It does not evaluate environment variables.
func (vc ValkeyCacheConfig) Validate() error {
	err := vc.ServerConfig.Validate()
	if err != nil {
		return err
	}

	if vc.PipelineMultiplex < 0 || vc.PipelineMultiplex > valkey.MaxPipelineMultiplex {
		return errInvalidPipelineMultiplex
	}

	return nil
}

// MarshalJSON implements the json.Marshaler interface.
func (vc ValkeyCacheConfig) MarshalJSON() ([]byte, error) {
	return json.Marshal(vc.output())
}

// MarshalYAML implements the yaml.Marshaler interface.
func (vc ValkeyCacheConfig) MarshalYAML() (any, error) {
	return vc.output(), nil
}

func (vc ValkeyCacheConfig) output() valkeyCacheConfigOutput {
	return valkeyCacheConfigOutput{
		Type:                   vc.Type(),
		ServerConfig:           vc.ServerConfig,
		ValkeyConnectionConfig: vc.ValkeyConnectionConfig,
	}
}

package memorycache

import (
	"encoding/json"

	"github.com/relychan/gocache"
)

// MemoryCacheConfig represents configurations of the in-memory cache store.
type MemoryCacheConfig struct {
	gocache.CacheOptions `yaml:",inline"`
}

type memoryCacheConfigOutput struct {
	gocache.CacheOptions `yaml:",inline"`

	Type gocache.CacheType `json:"type" yaml:"type"`
}

var _ gocache.CacheConfig = (*MemoryCacheConfig)(nil)

// Type returns the type of the cache store.
func (MemoryCacheConfig) Type() gocache.CacheType {
	return CacheTypeMemory
}

// Validate checks if the config is valid. Out-of-range options fall back to defaults, so it always succeeds.
func (MemoryCacheConfig) Validate() error {
	return nil
}

// MarshalJSON implements the json.Marshaler interface.
func (mc MemoryCacheConfig) MarshalJSON() ([]byte, error) {
	return json.Marshal(mc.output())
}

// MarshalYAML implements the yaml.Marshaler interface.
func (mc MemoryCacheConfig) MarshalYAML() (any, error) {
	return mc.output(), nil
}

func (mc MemoryCacheConfig) output() memoryCacheConfigOutput {
	return memoryCacheConfigOutput{Type: mc.Type(), CacheOptions: mc.CacheOptions}
}

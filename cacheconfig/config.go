// Package cacheconfig decodes the configuration of any cache store and creates the store from it.
package cacheconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/pb33f/go-yaml"
	"github.com/relychan/gocache"
	"github.com/relychan/gocache/cache/memorycache"
	"github.com/relychan/gocache/cache/rediscache"
	"github.com/relychan/gocache/cache/valkeycache"
	"github.com/relychan/goutils"
)

var (
	// ErrCacheTypeRequired occurs when the cache type is empty.
	ErrCacheTypeRequired = errors.New("cache type is required")
	// ErrUnsupportedCacheType occurs when the cache type is not supported.
	ErrUnsupportedCacheType = errors.New("unsupported cache type")
)

// CacheConfig represents the configuration of a cache store. The type field decides which store is used.
type CacheConfig struct {
	gocache.CacheConfig `yaml:",inline"`
}

type rawCacheConfig struct {
	Type gocache.CacheType `json:"type"`
}

// NewCacheConfig creates a CacheConfig from the config of a specific store.
func NewCacheConfig(inner gocache.CacheConfig) CacheConfig {
	return CacheConfig{CacheConfig: inner}
}

// Interface returns the underlying config.
func (cc CacheConfig) Interface() gocache.CacheConfig {
	return cc.CacheConfig
}

// IsZero checks if the config is empty.
func (cc CacheConfig) IsZero() bool {
	return cc.CacheConfig == nil
}

// Equal checks if this instance equals the target value.
func (cc CacheConfig) Equal(target CacheConfig) bool {
	return reflect.DeepEqual(cc.CacheConfig, target.CacheConfig)
}

// Validate checks if the config is valid.
func (cc CacheConfig) Validate() error {
	if cc.CacheConfig == nil {
		return ErrCacheTypeRequired
	}

	return cc.CacheConfig.Validate()
}

// MarshalJSON implements the json.Marshaler interface.
func (cc CacheConfig) MarshalJSON() ([]byte, error) {
	return json.Marshal(cc.CacheConfig)
}

// MarshalYAML implements the yaml.Marshaler interface.
func (cc CacheConfig) MarshalYAML() (any, error) {
	return cc.CacheConfig, nil
}

// UnmarshalJSON implements the json.Unmarshaler interface.
func (cc *CacheConfig) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}

	var temp rawCacheConfig

	err := json.Unmarshal(b, &temp)
	if err != nil {
		return err
	}

	config, err := newConfigByType(temp.Type)
	if err != nil {
		return err
	}

	err = json.Unmarshal(b, config)
	if err != nil {
		return err
	}

	cc.CacheConfig = config

	return nil
}

// UnmarshalYAML implements the custom behavior for the yaml.Unmarshaler interface.
func (cc *CacheConfig) UnmarshalYAML(value *yaml.Node) error {
	rawType, err := goutils.GetStringValueFromYAMLMap(value, "type")
	if err != nil {
		return err
	}

	if rawType == nil {
		return ErrCacheTypeRequired
	}

	config, err := newConfigByType(gocache.CacheType(*rawType))
	if err != nil {
		return err
	}

	err = value.Load(config)
	if err != nil {
		return err
	}

	cc.CacheConfig = config

	return nil
}

func newConfigByType(cacheType gocache.CacheType) (gocache.CacheConfig, error) {
	switch cacheType {
	case "":
		return nil, ErrCacheTypeRequired
	case memorycache.CacheTypeMemory:
		return new(memorycache.MemoryCacheConfig), nil
	case rediscache.CacheTypeRedis:
		return new(rediscache.RedisCacheConfig), nil
	case valkeycache.CacheTypeValkey:
		return new(valkeycache.ValkeyCacheConfig), nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedCacheType, cacheType)
	}
}

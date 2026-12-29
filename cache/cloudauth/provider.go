// Package cloudauth creates credentials providers for managed Redis and Valkey services of AWS, Google Cloud and Azure.
package cloudauth

import (
	"context"
	"fmt"

	"github.com/hasura/goenvconf"
	"github.com/relychan/gocache/cache/remotecache"
)

// NewCredentialsProvider creates a credentials provider from the auth and username of the config.
// It does not request any token. Variables are read from the process environment if getEnv is nil.
func NewCredentialsProvider(
	ctx context.Context,
	conf remotecache.ServerConfig,
	getEnv goenvconf.GetEnvFunc,
) (remotecache.CredentialsProvider, error) {
	if conf.Auth == nil {
		return nil, fmt.Errorf("%w: auth is not configured", remotecache.ErrInvalidAuth)
	}

	err := conf.Validate()
	if err != nil {
		return nil, err
	}

	if getEnv == nil {
		getEnv = goenvconf.GetOSEnv
	}

	username, err := getString(conf.Username, getEnv)
	if err != nil {
		return nil, fmt.Errorf("username: %w", err)
	}

	switch {
	case conf.Auth.AWS != nil:
		return newAWSProvider(ctx, *conf.Auth.AWS, username, getEnv)
	case conf.Auth.GCP != nil:
		return newGCPProvider(ctx, username)
	default:
		return newAzureProvider(*conf.Auth.Azure, username, getEnv)
	}
}

func getString(value *goenvconf.EnvString, getEnv goenvconf.GetEnvFunc) (string, error) {
	if value == nil || value.IsZero() {
		return "", nil
	}

	return value.GetCustom(getEnv)
}

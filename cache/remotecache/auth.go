package remotecache

import (
	"errors"
	"fmt"

	"github.com/hasura/goenvconf"
)

var (
	// ErrInvalidAuth occurs when the auth config is invalid or conflicts with other fields.
	ErrInvalidAuth = errors.New("invalid auth")
	// ErrCredentialsProviderRequired occurs when auth is configured but the store does not have a credentials provider.
	ErrCredentialsProviderRequired = errors.New(
		"auth requires a credentials provider, use cacheconfig or cloudauth to create it",
	)
	// ErrCredentialsProviderWithSentinel occurs when a credentials provider is used with sentinel.
	ErrCredentialsProviderWithSentinel = errors.New("credentials providers do not support sentinel")
)

// CacheAWSService represents the AWS service that hosts the cache.
type CacheAWSService string

const (
	// CacheAWSElastiCache is Amazon ElastiCache.
	CacheAWSElastiCache CacheAWSService = "elasticache"
	// CacheAWSMemoryDB is Amazon MemoryDB.
	CacheAWSMemoryDB CacheAWSService = "memorydb"
)

// CacheAuthConfig represents authentication with short-lived tokens of a cloud provider, instead of a password.
// Exactly one provider must be configured.
type CacheAuthConfig struct {
	// IAM authentication of Amazon ElastiCache and MemoryDB. The username and TLS are required.
	AWS *CacheAWSAuthConfig `json:"aws,omitempty" jsonschema:"oneof_required=aws" yaml:"aws,omitempty"`
	// IAM authentication of Google Cloud Memorystore for Valkey and Memorystore for Redis Cluster.
	// It uses Application Default Credentials. The username defaults to "default".
	GCP *CacheGCPAuthConfig `json:"gcp,omitempty" jsonschema:"oneof_required=gcp" yaml:"gcp,omitempty"`
	// Microsoft Entra authentication of Azure Managed Redis and Azure Cache for Redis. TLS is required.
	// The username defaults to the object ID in the token.
	Azure *CacheAzureAuthConfig `json:"azure,omitempty" jsonschema:"oneof_required=azure" yaml:"azure,omitempty"`
}

// CacheAWSAuthConfig represents configurations of AWS IAM authentication.
// AWS credentials are loaded from the default credential chain of the AWS SDK.
type CacheAWSAuthConfig struct {
	// AWS service that hosts the cache. Defaults to elasticache.
	Service CacheAWSService `json:"service,omitempty" jsonschema:"enum=elasticache,enum=memorydb,default=elasticache" yaml:"service,omitempty"`
	// Replication group ID or serverless cache name of ElastiCache, or cluster name of MemoryDB. It is not the endpoint.
	CacheName goenvconf.EnvString `json:"cacheName" yaml:"cacheName"`
	// AWS region of the cache. Defaults to the region of the environment or the shared config file.
	Region *goenvconf.EnvString `json:"region,omitempty" yaml:"region,omitempty"`
	// Must be true if the cache is an ElastiCache serverless cache, and false otherwise.
	Serverless bool `json:"serverless,omitempty" yaml:"serverless,omitempty"`
}

// CacheGCPAuthConfig represents configurations of Google Cloud IAM authentication. It does not have any option.
type CacheGCPAuthConfig struct{}

// CacheAzureAuthConfig represents configurations of Microsoft Entra authentication.
type CacheAzureAuthConfig struct {
	// Client ID of a user-assigned managed identity. DefaultAzureCredential of the Azure SDK is used if it is empty.
	ManagedIdentityClientID *goenvconf.EnvString `json:"managedIdentityClientId,omitempty" yaml:"managedIdentityClientId,omitempty"`
}

// Validate checks if the config is valid. It does not evaluate environment variables.
func (ac CacheAuthConfig) Validate() error {
	count := 0

	for _, enabled := range []bool{ac.AWS != nil, ac.GCP != nil, ac.Azure != nil} {
		if enabled {
			count++
		}
	}

	if count != 1 {
		return fmt.Errorf("%w: exactly one of aws, gcp and azure is required", ErrInvalidAuth)
	}

	if ac.AWS != nil {
		return ac.AWS.Validate()
	}

	return nil
}

// Validate checks if the config is valid. It does not evaluate environment variables.
func (ac CacheAWSAuthConfig) Validate() error {
	if ac.CacheName.IsZero() {
		return fmt.Errorf("%w: aws.cacheName is required", ErrInvalidAuth)
	}

	switch ac.GetService() {
	case CacheAWSElastiCache:
	case CacheAWSMemoryDB:
		if ac.Serverless {
			return fmt.Errorf("%w: aws.serverless requires elasticache", ErrInvalidAuth)
		}
	default:
		return fmt.Errorf("%w: unsupported aws.service %q", ErrInvalidAuth, ac.Service)
	}

	return nil
}

// GetService returns the AWS service. Defaults to ElastiCache.
func (ac CacheAWSAuthConfig) GetService() CacheAWSService {
	if ac.Service == "" {
		return CacheAWSElastiCache
	}

	return ac.Service
}

// validateAuth checks the auth config and the fields that depend on it.
func (sc ServerConfig) validateAuth() error {
	if sc.Auth == nil {
		return nil
	}

	err := sc.Auth.Validate()
	if err != nil {
		return err
	}

	switch {
	case sc.hasPassword():
		return fmt.Errorf("%w: it can not be used with password", ErrInvalidAuth)
	case sc.Sentinel != nil:
		return ErrCredentialsProviderWithSentinel
	case sc.Auth.AWS != nil && (sc.Username == nil || sc.Username.IsZero()):
		return fmt.Errorf("%w: aws requires username", ErrInvalidAuth)
	case sc.TLS == nil && sc.Auth.GCP == nil:
		// These services reject tokens without TLS. It is optional in Memorystore.
		return fmt.Errorf("%w: aws and azure require tls", ErrInvalidAuth)
	default:
		return nil
	}
}

func (sc ServerConfig) hasPassword() bool {
	return sc.Password != nil && !sc.Password.IsZero()
}

// NewCredentialsCache creates the cache of dynamic credentials for a store.
// It returns nil if the store should use the username and password of the config.
func (sc ServerConfig) NewCredentialsCache(
	provider CredentialsProvider,
) (*CredentialsCache, error) {
	if provider == nil {
		if sc.Auth != nil {
			return nil, ErrCredentialsProviderRequired
		}

		return nil, nil
	}

	if sc.hasPassword() {
		return nil, nil
	}

	if sc.Sentinel != nil {
		// valkey-go would send the credentials of the server to sentinels.
		return nil, ErrCredentialsProviderWithSentinel
	}

	return NewCredentialsCache(provider), nil
}

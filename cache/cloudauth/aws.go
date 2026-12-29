package cloudauth

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awssigner "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/hasura/goenvconf"
	"github.com/relychan/gocache/cache/remotecache"
)

const (
	// The maximum validity of a token. AWS closes connections after 12 hours unless they are authenticated again.
	awsTokenLifetime = 15 * time.Minute
	// SHA-256 of the empty request body.
	emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

// awsProvider creates tokens for ElastiCache and MemoryDB. A token is a presigned request without the scheme.
//
//   - https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/auth-iam.html
//   - https://docs.aws.amazon.com/memorydb/latest/devguide/auth-iam.html
type awsProvider struct {
	credentials aws.CredentialsProvider
	signer      *awssigner.Signer
	service     string
	region      string
	cacheName   string
	username    string
	serverless  bool
}

func newAWSProvider(
	ctx context.Context,
	conf remotecache.CacheAWSAuthConfig,
	username string,
	getEnv goenvconf.GetEnvFunc,
) (*awsProvider, error) {
	if username == "" {
		return nil, fmt.Errorf("%w: aws requires username", remotecache.ErrInvalidAuth)
	}

	cacheName, err := conf.CacheName.GetCustom(getEnv)
	if err != nil {
		return nil, fmt.Errorf("auth.aws.cacheName: %w", err)
	}

	if cacheName == "" {
		return nil, fmt.Errorf("%w: aws.cacheName is required", remotecache.ErrInvalidAuth)
	}

	region, err := getString(conf.Region, getEnv)
	if err != nil {
		return nil, fmt.Errorf("auth.aws.region: %w", err)
	}

	// An empty region is ignored.
	awsConfig, err := config.LoadDefaultConfig(
		ctx,
		config.WithRegion(region),
		config.WithCredentialsCacheOptions(func(options *aws.CredentialsCacheOptions) {
			// A token is invalid when the credentials that signed it expire.
			options.ExpiryWindow = 5 * time.Minute
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load the aws config: %w", err)
	}

	if awsConfig.Region == "" {
		return nil, fmt.Errorf("%w: aws.region is required", remotecache.ErrInvalidAuth)
	}

	return &awsProvider{
		credentials: awsConfig.Credentials,
		signer:      awssigner.NewSigner(),
		service:     string(conf.GetService()),
		region:      awsConfig.Region,
		// AWS converts names to lowercase when caches are created.
		cacheName:  strings.ToLower(cacheName),
		username:   username,
		serverless: conf.Serverless,
	}, nil
}

// GetCredentials signs a new token.
func (ap *awsProvider) GetCredentials(ctx context.Context) (remotecache.Credentials, error) {
	credentials, err := ap.credentials.Retrieve(ctx)
	if err != nil {
		return remotecache.Credentials{}, fmt.Errorf("failed to get aws credentials: %w", err)
	}

	query := url.Values{
		"Action":        {"connect"},
		"User":          {ap.username},
		"X-Amz-Expires": {strconv.Itoa(int(awsTokenLifetime.Seconds()))},
	}
	if ap.serverless {
		// The server rejects tokens of replication groups that have this parameter.
		query.Set("ResourceType", "ServerlessCache")
	}

	target := url.URL{Scheme: "http", Host: ap.cacheName, Path: "/", RawQuery: query.Encode()}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return remotecache.Credentials{}, err
	}

	now := time.Now()

	signedURL, _, err := ap.signer.PresignHTTP(
		ctx, credentials, request, emptyPayloadHash, ap.service, ap.region, now,
	)
	if err != nil {
		return remotecache.Credentials{}, fmt.Errorf("failed to sign the aws token: %w", err)
	}

	expiresAt := now.Add(awsTokenLifetime)
	if credentials.CanExpire && credentials.Expires.Before(expiresAt) {
		expiresAt = credentials.Expires
	}

	return remotecache.Credentials{
		Username:  ap.username,
		Password:  strings.TrimPrefix(signedURL, "http://"),
		ExpiresAt: expiresAt,
	}, nil
}

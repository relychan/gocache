package remotecache

import (
	"crypto/tls"
	"log/slog"
	"time"

	"github.com/hasura/goenvconf"
)

// Credentials holds the evaluated username and password.
type Credentials struct {
	Username string
	Password string
	// ExpiresAt is the time when the server stops accepting the password. Zero means it is unknown or never expires.
	ExpiresAt time.Time
}

// Server holds the evaluated values of a ServerConfig.
type Server struct {
	Mode                Mode
	Addresses           []string
	Credentials         Credentials
	SentinelCredentials Credentials
	// TLS is nil if TLS is disabled.
	TLS *tls.Config
}

// StoreOptions holds optional dependencies of a remote store. The zero value is ready to use.
type StoreOptions[T any] struct {
	// Codec encodes and decodes values. Defaults to DefaultCodec.
	Codec Codec[T]
	// GetEnv reads environment variables that are referenced by the config. Defaults to the process environment.
	GetEnv goenvconf.GetEnvFunc
	// CredentialsProvider returns credentials that change over time. It is used if the config does not have a password.
	// cacheconfig creates it from the auth config, which has a higher priority than this field.
	CredentialsProvider CredentialsProvider
	// Logger defaults to [slog.Default].
	Logger *slog.Logger
}

// GetLogger returns the configured logger, or the default logger.
func (so StoreOptions[T]) GetLogger() *slog.Logger {
	if so.Logger == nil {
		return slog.Default()
	}

	return so.Logger
}

// GetCodec returns the configured codec, or the default codec.
func (so StoreOptions[T]) GetCodec() Codec[T] {
	if so.Codec == nil {
		return DefaultCodec[T]()
	}

	return so.Codec
}

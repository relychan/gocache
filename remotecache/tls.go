package remotecache

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hasura/goenvconf"
)

var (
	errPEMAndFile         = errors.New("provide either the PEM string or the file, but not both")
	errInvalidCertificate = errors.New("no valid PEM certificate found")
	errIncompleteKeyPair  = errors.New("both the client certificate and the key are required")
)

// CacheTLSConfig represents TLS configurations of the client.
type CacheTLSConfig struct {
	// Path to the CA certificate that verifies the server. System certificates are used if no CA is configured.
	CAFile *goenvconf.EnvString `json:"caFile,omitempty" yaml:"caFile,omitempty"`
	// Alternative to caFile. The PEM content is encoded in base64.
	CAPem *goenvconf.EnvString `json:"caPem,omitempty" yaml:"caPem,omitempty"`
	// Path to the client certificate for mutual TLS.
	CertFile *goenvconf.EnvString `json:"certFile,omitempty" yaml:"certFile,omitempty"`
	// Alternative to certFile. The PEM content is encoded in base64.
	CertPem *goenvconf.EnvString `json:"certPem,omitempty" yaml:"certPem,omitempty"`
	// Path to the key of the client certificate.
	KeyFile *goenvconf.EnvString `json:"keyFile,omitempty" yaml:"keyFile,omitempty"`
	// Alternative to keyFile. The PEM content is encoded in base64.
	KeyPem *goenvconf.EnvString `json:"keyPem,omitempty" yaml:"keyPem,omitempty"`
	// Server name to verify the server certificate. Defaults to the host of the address.
	ServerName *goenvconf.EnvString `json:"serverName,omitempty" yaml:"serverName,omitempty"`
	// Skip verifying the server certificate. It is insecure and should be used for testing only.
	InsecureSkipVerify *goenvconf.EnvBool `json:"insecureSkipVerify,omitempty" yaml:"insecureSkipVerify,omitempty"`
}

// Load evaluates environment variables and loads certificates. The minimum version is TLS 1.2.
func (tc CacheTLSConfig) Load(getEnv goenvconf.GetEnvFunc) (*tls.Config, error) {
	result := &tls.Config{MinVersion: tls.VersionTLS12}

	var err error

	result.ServerName, err = resolveString(tc.ServerName, getEnv)
	if err != nil {
		return nil, fmt.Errorf("serverName: %w", err)
	}

	if tc.InsecureSkipVerify != nil && !tc.InsecureSkipVerify.IsZero() {
		result.InsecureSkipVerify, err = tc.InsecureSkipVerify.GetCustom(getEnv) //nolint:gosec
		if err != nil {
			return nil, fmt.Errorf("insecureSkipVerify: %w", err)
		}
	}

	caPEM, err := loadPEM(tc.CAPem, tc.CAFile, getEnv)
	if err != nil {
		return nil, fmt.Errorf("ca: %w", err)
	}

	if len(caPEM) > 0 {
		result.RootCAs = x509.NewCertPool()

		if !result.RootCAs.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("ca: %w", errInvalidCertificate)
		}
	}

	certPEM, err := loadPEM(tc.CertPem, tc.CertFile, getEnv)
	if err != nil {
		return nil, fmt.Errorf("cert: %w", err)
	}

	keyPEM, err := loadPEM(tc.KeyPem, tc.KeyFile, getEnv)
	if err != nil {
		return nil, fmt.Errorf("key: %w", err)
	}

	if len(certPEM) == 0 && len(keyPEM) == 0 {
		return result, nil
	}

	if len(certPEM) == 0 || len(keyPEM) == 0 {
		return nil, errIncompleteKeyPair
	}

	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("failed to load the client certificate: %w", err)
	}

	result.Certificates = []tls.Certificate{certificate}

	return result, nil
}

func loadPEM(
	pemEnv *goenvconf.EnvString,
	fileEnv *goenvconf.EnvString,
	getEnv goenvconf.GetEnvFunc,
) ([]byte, error) {
	encoded, err := resolveString(pemEnv, getEnv)
	if err != nil {
		return nil, err
	}

	path, err := resolveString(fileEnv, getEnv)
	if err != nil {
		return nil, err
	}

	switch {
	case encoded != "" && path != "":
		return nil, errPEMAndFile
	case encoded != "":
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("invalid base64 string: %w", err)
		}

		return data, nil
	case path != "":
		return os.ReadFile(filepath.Clean(path))
	default:
		return nil, nil
	}
}

// Package grpcclient connects to the TLS gRPC servers run by the engine and backtester
package grpcclient

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"

	"github.com/thrasher-corp/gocryptotrader/gctrpc/auth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// ErrCertificateNotMLDSA87 is returned when a gRPC TLS certificate is signed with an algorithm other than ML-DSA-87
var ErrCertificateNotMLDSA87 = errors.New("gRPC TLS certificate is not signed with ML-DSA-87")

// New returns a gRPC client connection which verifies the server against the certificate in certFile and sends the
// Basic auth credentials with every call
func New(target, certFile, username, password string) (*grpc.ClientConn, error) {
	creds, err := credentials.NewClientTLSFromFile(certFile, "")
	if err != nil {
		return nil, fmt.Errorf("error loading gRPC TLS certificate: %w", err)
	}
	return grpc.NewClient(target,
		grpc.WithTransportCredentials(creds),
		grpc.WithPerRPCCredentials(auth.BasicAuth{Username: username, Password: password}),
		// Otherwise gRPC's DNS resolver waits on a TXT query for a service config before it reports the server's addresses
		grpc.WithDisableServiceConfig(),
	)
}

// CheckCertificateAlgorithm returns ErrCertificateNotMLDSA87 when a certificate New trusts in certFile is signed with
// an algorithm other than ML-DSA-87. It skips a certFile that is not a regular file, since New has already read a
// stream such as a FIFO and reading it again would wait for another writer
func CheckCertificateAlgorithm(certFile string) error {
	if info, err := os.Stat(certFile); err == nil && !info.Mode().IsRegular() {
		return nil
	}
	pemData, err := os.ReadFile(certFile)
	if err != nil {
		return fmt.Errorf("error reading gRPC TLS certificate: %w", err)
	}
	// The blocks x509.CertPool.AppendCertsFromPEM adds to the pool New verifies the server against
	for block, rest := pem.Decode(pemData); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || cert.SignatureAlgorithm == x509.MLDSA87 {
			continue
		}
		algorithm := cert.SignatureAlgorithm.String()
		if cert.SignatureAlgorithm == x509.UnknownSignatureAlgorithm {
			algorithm = "an unrecognised algorithm"
		}
		return fmt.Errorf("%w: %s holds a certificate signed with %s. If the server's cert.pem is not signed with ML-DSA-87, remove its cert.pem and key.pem and restart it to generate an ML-DSA-87 pair naming localhost and the server's host name. Then use only the server's ML-DSA-87 cert.pem", ErrCertificateNotMLDSA87, certFile, algorithm)
	}
	return nil
}

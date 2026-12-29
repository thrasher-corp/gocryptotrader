// Package certificate provides X.509 certificate helpers for tests
package certificate

import (
	"bytes"
	"crypto/x509"
	"testing"

	"github.com/stretchr/testify/require"
)

// WithUnrecognisedSignatureAlgorithm returns the certificate certDER encodes with its SHA256-RSA signature algorithm
// identifiers changed to SHA224-RSA, which x509 does not recognise. It stops the test unless certDER is one certificate
// signed with SHA256-RSA that names SHA256-RSA nowhere else
func WithUnrecognisedSignatureAlgorithm(tb testing.TB, certDER []byte) *x509.Certificate {
	tb.Helper()
	sha256WithRSA := []byte{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x0b}
	sha224WithRSA := []byte{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x0e}
	cert, err := x509.ParseCertificate(certDER)
	require.NoError(tb, err, "ParseCertificate must not error")
	require.Equal(tb, x509.SHA256WithRSA, cert.SignatureAlgorithm, "certificate must be signed with SHA256-RSA")
	require.Equal(tb, 2, bytes.Count(certDER, sha256WithRSA), "certificate must name SHA256-RSA only as its signature algorithm")
	cert, err = x509.ParseCertificate(bytes.ReplaceAll(certDER, sha256WithRSA, sha224WithRSA))
	require.NoError(tb, err, "ParseCertificate must not error")
	require.Equal(tb, x509.UnknownSignatureAlgorithm, cert.SignatureAlgorithm, "x509 must not recognise SHA224-RSA")
	return cert
}

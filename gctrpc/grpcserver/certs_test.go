package grpcserver

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mockCert(t *testing.T, pemType string, notAfter time.Time) []byte {
	t.Helper()
	privKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{Organization: []string{"gocryptotrader"}},
		NotBefore:    time.Now().Add(-2 * time.Hour),
		NotAfter:     notAfter,
	}
	derBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &privKey.PublicKey, privKey)
	require.NoError(t, err, "CreateCertificate must not error")
	return pem.EncodeToMemory(&pem.Block{Type: pemType, Bytes: derBytes})
}

// newCert returns a CA certificate for key in organisation, self-signed unless issuer and issuerKey are set
func newCert(t *testing.T, key crypto.Signer, organisation string, issuer *x509.Certificate, issuerKey crypto.Signer) *x509.Certificate {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{Organization: []string{organisation}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	if issuer == nil {
		issuer, issuerKey = template, key
	}
	derBytes, err := x509.CreateCertificate(rand.Reader, template, issuer, key.Public(), issuerKey)
	require.NoError(t, err, "CreateCertificate must not error")
	cert, err := x509.ParseCertificate(derBytes)
	require.NoError(t, err, "ParseCertificate must not error")
	return cert
}

// writePair writes cert and key to cert.pem and key.pem in dir
func writePair(t *testing.T, dir string, cert *x509.Certificate, key crypto.Signer) {
	t.Helper()
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err, "MarshalPKCS8PrivateKey must not error")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cert.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o600), "WriteFile must not error")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600), "WriteFile must not error")
}

func TestVerifyCert(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pemData []byte
		wantErr error
	}{
		{name: "valid certificate", pemData: mockCert(t, "CERTIFICATE", time.Now().Add(time.Hour))},
		{name: "no PEM data", wantErr: errCertDataIsNil},
		{name: "wrong PEM type", pemData: mockCert(t, "MEOW", time.Now().Add(time.Hour)), wantErr: errCertTypeInvalid},
		{name: "expired certificate", pemData: mockCert(t, "CERTIFICATE", time.Now().Add(-time.Hour)), wantErr: errCertExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cert, err := verifyCert(tc.pemData)
			assert.ErrorIs(t, err, tc.wantErr, "verifyCert should return the expected error")
			assert.Equal(t, tc.wantErr == nil, cert != nil, "verifyCert should return the certificate only when it is valid")
		})
	}

	t.Run("unparsable certificate", func(t *testing.T) {
		t.Parallel()
		pemData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not DER")})
		_, err := verifyCert(pemData)
		assert.ErrorContains(t, err, "unable to parse TLS certificate", "verifyCert should report a parse failure")
	})
}

func TestGenerateCert(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, GenerateCert(dir), "GenerateCert must not error")

	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	_, err := tls.LoadX509KeyPair(certFile, keyFile)
	require.NoError(t, err, "LoadX509KeyPair must load the generated pair")

	pemData, err := os.ReadFile(certFile)
	require.NoError(t, err, "ReadFile must not error")
	cert, err := verifyCert(pemData)
	require.NoError(t, err, "verifyCert must accept the generated certificate")
	pub, ok := cert.PublicKey.(*mldsa.PublicKey)
	require.True(t, ok, "certificate key must be ML-DSA")
	assert.Equal(t, mldsa.MLDSA87(), pub.Parameters(), "certificate key should be ML-DSA-87")
	assert.Equal(t, x509.MLDSA87, cert.SignatureAlgorithm, "certificate should be signed with ML-DSA-87")
	assert.Equal(t, x509.KeyUsageDigitalSignature|x509.KeyUsageCertSign, cert.KeyUsage, "certificate key usage should only allow signing")
	assert.Equal(t, []string{certOrganisation}, cert.Subject.Organization, "certificate should name GoCryptoTrader's organisation")
	assert.Contains(t, cert.DNSNames, "localhost", "certificate should cover the default localhost listen address")
	for _, want := range []string{"127.0.0.1", "::1"} {
		assert.Truef(t, slices.ContainsFunc(cert.IPAddresses, net.ParseIP(want).Equal), "certificate should cover %s", want)
	}

	keyData, err := os.ReadFile(keyFile)
	require.NoError(t, err, "ReadFile must not error")
	block, _ := pem.Decode(keyData)
	require.NotNil(t, block, "generated key must be PEM encoded")
	assert.Equal(t, "PRIVATE KEY", block.Type, "generated key should be PKCS #8 encoded")
}

func TestGeneratedWithOutdatedKey(t *testing.T) {
	t.Parallel()
	p256Key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	mldsa65Key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	require.NoError(t, err, "GenerateKey must not error")
	mldsa87Key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	require.NoError(t, err, "GenerateKey must not error")
	issuer := newCert(t, mldsa87Key, "example", nil, nil)
	for _, tc := range []struct {
		name string
		cert *x509.Certificate
		want bool
	}{
		{name: "generated with ML-DSA-87", cert: newCert(t, mldsa87Key, certOrganisation, nil, nil)},
		{name: "generated with ML-DSA-65", cert: newCert(t, mldsa65Key, certOrganisation, nil, nil), want: true},
		{name: "generated with ECDSA P-256", cert: newCert(t, p256Key, certOrganisation, nil, nil), want: true},
		{name: "self-signed for another organisation", cert: newCert(t, p256Key, "example", nil, nil)},
		{name: "issued by another key", cert: newCert(t, p256Key, certOrganisation, issuer, mldsa87Key)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, generatedWithOutdatedKey(tc.cert), "generatedWithOutdatedKey should report whether GoCryptoTrader replaces the certificate")
		})
	}
}

func TestCheckCerts(t *testing.T) {
	t.Parallel()

	t.Run("generates a missing pair", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, CheckCerts(dir), "CheckCerts must not error")
		assert.FileExists(t, filepath.Join(dir, "cert.pem"), "CheckCerts should write cert.pem")
		assert.FileExists(t, filepath.Join(dir, "key.pem"), "CheckCerts should write key.pem")
	})

	t.Run("keeps a valid pair", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, GenerateCert(dir), "GenerateCert must not error")
		before, err := os.ReadFile(filepath.Join(dir, "cert.pem"))
		require.NoError(t, err, "ReadFile must not error")
		require.NoError(t, CheckCerts(dir), "CheckCerts must not error")
		after, err := os.ReadFile(filepath.Join(dir, "cert.pem"))
		require.NoError(t, err, "ReadFile must not error")
		assert.Equal(t, before, after, "CheckCerts should keep a valid certificate")
	})

	for _, missing := range []string{"cert.pem", "key.pem"} {
		t.Run("regenerates when "+missing+" is missing", func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			require.NoError(t, GenerateCert(dir), "GenerateCert must not error")
			require.NoError(t, os.Remove(filepath.Join(dir, missing)), "Remove must not error")
			require.NoError(t, CheckCerts(dir), "CheckCerts must not error")
			_, err := tls.LoadX509KeyPair(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
			assert.NoError(t, err, "CheckCerts should leave a matching key pair")
		})
	}

	t.Run("regenerates an expired certificate", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, GenerateCert(dir), "GenerateCert must not error")
		certFile := filepath.Join(dir, "cert.pem")
		require.NoError(t, os.WriteFile(certFile, mockCert(t, "CERTIFICATE", time.Now().Add(-time.Hour)), 0o600), "WriteFile must not error")
		require.NoError(t, CheckCerts(dir), "CheckCerts must not error")
		pemData, err := os.ReadFile(certFile)
		require.NoError(t, err, "ReadFile must not error")
		_, err = verifyCert(pemData)
		assert.NoError(t, err, "CheckCerts should replace the expired certificate")
	})

	t.Run("regenerates a generated certificate with an outdated key", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err, "GenerateKey must not error")
		writePair(t, dir, newCert(t, key, certOrganisation, nil, nil), key)
		require.NoError(t, CheckCerts(dir), "CheckCerts must not error")
		keyPair, err := tls.LoadX509KeyPair(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
		require.NoError(t, err, "LoadX509KeyPair must load the regenerated pair")
		assert.Equal(t, x509.MLDSA87, keyPair.Leaf.SignatureAlgorithm, "CheckCerts should replace the certificate with an ML-DSA-87 one")
	})

	t.Run("keeps a certificate it did not generate", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err, "GenerateKey must not error")
		writePair(t, dir, newCert(t, key, "example", nil, nil), key)
		before, err := os.ReadFile(filepath.Join(dir, "cert.pem"))
		require.NoError(t, err, "ReadFile must not error")
		require.NoError(t, CheckCerts(dir), "CheckCerts must not error")
		after, err := os.ReadFile(filepath.Join(dir, "cert.pem"))
		require.NoError(t, err, "ReadFile must not error")
		assert.Equal(t, before, after, "CheckCerts should keep a certificate GoCryptoTrader did not generate")
	})

	t.Run("rejects an invalid certificate", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, GenerateCert(dir), "GenerateCert must not error")
		require.NoError(t, os.WriteFile(filepath.Join(dir, "cert.pem"), []byte("not a certificate"), 0o600), "WriteFile must not error")
		assert.ErrorIs(t, CheckCerts(dir), errCertDataIsNil, "CheckCerts should return the verification error")
	})
}

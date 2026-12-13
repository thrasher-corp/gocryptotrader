package grpcserver

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/certificate"
	"github.com/thrasher-corp/gocryptotrader/log"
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

// earlierReleaseCert returns a certificate for key from the template earlier releases generated their P-256 certificates
// from on a machine named host, changed by modify when set
func earlierReleaseCert(t *testing.T, key crypto.Signer, host string, modify func(*x509.Certificate)) *x509.Certificate {
	t.Helper()
	serialNumber, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	require.NoError(t, err, "Int must not error")
	dnsNames := []string{host}
	if host != "localhost" {
		dnsNames = append(dnsNames, "localhost")
	}
	template := &x509.Certificate{
		SerialNumber:          serialNumber,
		Subject:               pkix.Name{Organization: []string{"gocryptotrader"}, CommonName: host},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour * 24 * 365),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
		DNSNames:              dnsNames,
	}
	if modify != nil {
		modify(template)
	}
	derBytes, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	require.NoError(t, err, "CreateCertificate must not error")
	cert, err := x509.ParseCertificate(derBytes)
	require.NoError(t, err, "ParseCertificate must not error")
	return cert
}

// captureLogs collects GoCryptoTrader's log messages, each after its level's header and its sublogger's name, until the
// test ends. The log config and hook are process-wide, so neither the test nor its parents may run in parallel
func captureLogs(t *testing.T) *strings.Builder {
	t.Helper()
	logged := new(strings.Builder)
	require.NoError(t, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
	require.NoError(t, log.SetupGlobalLogger("captureLogs", false), "SetupGlobalLogger must not error")
	log.SetCustomLogHook(func(header, subLoggerName string, a ...any) bool {
		fmt.Fprintln(logged, append([]any{header, subLoggerName}, a...)...)
		return true
	})
	t.Cleanup(func() {
		log.SetCustomLogHook(nil)
		assert.NoError(t, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
	})
	return logged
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
	p384Key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err, "GenerateKey must not error")
	mldsa65Key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	require.NoError(t, err, "GenerateKey must not error")
	mldsa87Key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	require.NoError(t, err, "GenerateKey must not error")
	issuer := newCert(t, mldsa87Key, "example", nil, nil)
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	caCert := newCert(t, caKey, certOrganisation, nil, nil)
	host, err := os.Hostname()
	require.NoError(t, err, "Hostname must not error")
	otherHost := "other-" + host
	recasedHost := strings.ToUpper(host)
	if recasedHost == host {
		recasedHost = strings.ToLower(host)
	}
	recasedLocalhost := "LOCALHOST"
	if host == recasedLocalhost {
		recasedLocalhost = "LocalHost"
	}
	earlierRelease := func(key crypto.Signer, modify func(*x509.Certificate)) *x509.Certificate {
		return earlierReleaseCert(t, key, host, modify)
	}
	for _, tc := range []struct {
		name string
		cert *x509.Certificate
		want bool
	}{
		{name: "generated with ML-DSA-87", cert: newCert(t, mldsa87Key, certOrganisation, nil, nil)},
		{name: "generated with ML-DSA-65", cert: newCert(t, mldsa65Key, certOrganisation, nil, nil)},
		{name: "generated with ECDSA P-256", cert: newCert(t, p256Key, certOrganisation, nil, nil), want: true},
		{name: "self-signed for another organisation", cert: newCert(t, p256Key, "example", nil, nil)},
		{name: "signed by its own key for another organisation with GoCryptoTrader's as issuer", cert: newCert(t, p256Key, "example", &x509.Certificate{Subject: pkix.Name{Organization: []string{certOrganisation}}}, p256Key)},
		{name: "issued by another key", cert: newCert(t, p256Key, certOrganisation, issuer, mldsa87Key)},
		{name: "issued by another P-256 key for the same organisation", cert: newCert(t, p256Key, certOrganisation, caCert, caKey)},
		{name: "generated by an earlier release", cert: earlierRelease(p256Key, nil), want: true},
		{name: "generated by an earlier release on a host named localhost", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.Subject.CommonName, c.DNSNames = "localhost", []string{"localhost"} }), want: true},
		{name: "generated by an earlier release on another host", cert: earlierRelease(p256Key, func(c *x509.Certificate) {
			c.Subject.CommonName, c.DNSNames = otherHost, []string{otherHost, "localhost"}
		})},
		{name: "earlier template with ECDSA P-384", cert: earlierRelease(p384Key, func(c *x509.Certificate) { c.SignatureAlgorithm = x509.ECDSAWithSHA256 })},
		{name: "earlier template with RSA", cert: earlierRelease(rsaKey, nil)},
		{name: "earlier template for no organisation", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.Subject.Organization = nil })},
		{name: "earlier template for another organisation as well", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.Subject.Organization = append(c.Subject.Organization, "example") })},
		// DER sorts a set's values by their encoding, shortest first, so this name decodes after "gocryptotrader" and "example" before it
		{name: "earlier template for another organisation with a longer name as well", cert: earlierRelease(p256Key, func(c *x509.Certificate) {
			c.Subject.Organization = append(c.Subject.Organization, "example operations department")
		})},
		{name: "earlier template for an organisation extending GoCryptoTrader's", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.Subject.Organization = []string{certOrganisation + "-ops"} })},
		{name: "earlier template for a recased organisation", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.Subject.Organization = []string{"GoCryptoTrader"} })},
		{name: "earlier template naming another host as well", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.DNSNames = append(c.DNSNames, otherHost) })},
		{name: "earlier template with no IP addresses naming another host", cert: earlierRelease(p256Key, func(c *x509.Certificate) {
			c.IPAddresses, c.DNSNames = nil, append(c.DNSNames, otherHost)
		})},
		// A host name without letters has no other case, and LOCALHOST's other case is localhost
		{name: "earlier template naming this host with its case changed", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.DNSNames[0] = recasedHost }), want: recasedHost == host || recasedHost == "localhost"},
		{name: "earlier template naming this host in another domain", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.DNSNames[0] = host + ".example" })},
		{name: "earlier template naming localhost in capitals", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.DNSNames[len(c.DNSNames)-1] = recasedLocalhost })},
		{name: "earlier template naming another loopback address", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.IPAddresses = append(c.IPAddresses, net.ParseIP("127.0.0.2")) })},
		{name: "earlier template with no DNS names naming another loopback address", cert: earlierRelease(p256Key, func(c *x509.Certificate) {
			c.DNSNames, c.IPAddresses = nil, append(c.IPAddresses, net.ParseIP("127.0.0.2"))
		})},
		{name: "earlier template naming only another loopback address", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.IPAddresses = []net.IP{net.ParseIP("127.0.0.2")} })},
		{name: "earlier template naming another address", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.IPAddresses = append(c.IPAddresses, net.ParseIP("192.0.2.1")) })},
		{name: "earlier template naming a private address", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.IPAddresses[0] = net.ParseIP("192.168.1.10") })},
		{name: "earlier template naming another IPv6 address", cert: earlierRelease(p256Key, func(c *x509.Certificate) { c.IPAddresses = append(c.IPAddresses, net.ParseIP("2001:db8::1")) })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, generatedWithOutdatedKey(tc.cert), "generatedWithOutdatedKey should report whether GoCryptoTrader replaces the certificate")
		})
	}
}

func TestCheckCerts(t *testing.T) { //nolint:tparallel // The warning cases capture process-wide log output, so they run before the parallel cases
	// Not parallel: the warning cases set the process-wide log config, hook and working directory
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

	t.Run("keeps an operator's RSA pair for GoCryptoTrader's organisation", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err, "GenerateKey must not error")
		cert := newCert(t, key, certOrganisation, nil, nil)
		writePair(t, dir, cert, key)
		require.NoError(t, CheckCerts(dir), "CheckCerts must not error")
		keyPair, err := tls.LoadX509KeyPair(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
		require.NoError(t, err, "LoadX509KeyPair must load the kept pair")
		assert.Equal(t, cert.Raw, keyPair.Leaf.Raw, "CheckCerts should keep the certificate")
		assert.True(t, key.Equal(keyPair.PrivateKey), "CheckCerts should keep the key")
	})

	t.Run("rejects an invalid certificate", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, GenerateCert(dir), "GenerateCert must not error")
		require.NoError(t, os.WriteFile(filepath.Join(dir, "cert.pem"), []byte("not a certificate"), 0o600), "WriteFile must not error")
		assert.ErrorIs(t, CheckCerts(dir), errCertDataIsNil, "CheckCerts should return the verification error")
	})

	host, err := os.Hostname()
	require.NoError(t, err, "Hostname must not error")
	writeRSAPair := func(t *testing.T, dir string) {
		t.Helper()
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err, "GenerateKey must not error")
		writePair(t, dir, newCert(t, key, "example", nil, nil), key)
	}
	for _, tc := range []struct {
		name           string
		write          func(t *testing.T, dir string)
		inSubdirectory string
		inWorkingDir   bool
		wantReplaced   bool
		wantAlgorithm  string
	}{
		{name: "warns about a kept P-256 pair an earlier release generated under another host name", write: func(t *testing.T, dir string) {
			t.Helper()
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			require.NoError(t, err, "GenerateKey must not error")
			writePair(t, dir, earlierReleaseCert(t, key, "other-"+host, nil), key)
		}, wantAlgorithm: "ECDSA-SHA256"},
		{name: "warns about a kept ML-DSA-87 pair issued by a P-256 CA", write: func(t *testing.T, dir string) {
			t.Helper()
			caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			require.NoError(t, err, "GenerateKey must not error")
			key, err := mldsa.GenerateKey(mldsa.MLDSA87())
			require.NoError(t, err, "GenerateKey must not error")
			writePair(t, dir, newCert(t, key, "example", newCert(t, caKey, "example CA", nil, nil), caKey), key)
		}, wantAlgorithm: "ECDSA-SHA256"},
		{name: "warns about a kept RSA pair", write: writeRSAPair, wantAlgorithm: "SHA256-RSA"},
		{name: "warns about a kept Ed25519 pair", write: func(t *testing.T, dir string) {
			t.Helper()
			_, key, err := ed25519.GenerateKey(rand.Reader)
			require.NoError(t, err, "GenerateKey must not error")
			writePair(t, dir, newCert(t, key, "example", nil, nil), key)
		}, wantAlgorithm: "Ed25519"},
		{name: "warns about a kept P-256 end-entity pair", write: func(t *testing.T, dir string) {
			t.Helper()
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			require.NoError(t, err, "GenerateKey must not error")
			writePair(t, dir, earlierReleaseCert(t, key, host, func(c *x509.Certificate) {
				c.Subject.Organization = []string{"example"}
				c.IsCA = false
				c.KeyUsage = x509.KeyUsageDigitalSignature
			}), key)
		}, wantAlgorithm: "ECDSA-SHA256"},
		{name: "warns about a kept ML-DSA-65 pair", write: func(t *testing.T, dir string) {
			t.Helper()
			key, err := mldsa.GenerateKey(mldsa.MLDSA65())
			require.NoError(t, err, "GenerateKey must not error")
			writePair(t, dir, newCert(t, key, certOrganisation, nil, nil), key)
		}, wantAlgorithm: "ML-DSA-65"},
		{name: "warns about a kept pair signed with an algorithm x509 does not recognise", write: func(t *testing.T, dir string) {
			t.Helper()
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			require.NoError(t, err, "GenerateKey must not error")
			writePair(t, dir, certificate.WithUnrecognisedSignatureAlgorithm(t, newCert(t, key, "example", nil, nil).Raw), key)
		}, wantAlgorithm: "an unrecognised algorithm"},
		{name: "names the files alone for a kept pair in the working directory", write: writeRSAPair, inWorkingDir: true, wantAlgorithm: "SHA256-RSA"},
		{name: "names the files for a kept pair in a directory whose name holds a percent sign", write: writeRSAPair, inSubdirectory: "100%done", wantAlgorithm: "SHA256-RSA"},
		{name: "does not warn about an ML-DSA-87 pair", write: func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, GenerateCert(dir), "GenerateCert must not error")
		}},
		{name: "does not warn about keeping a P-256 pair an earlier release generated for this host, which it replaces", write: func(t *testing.T, dir string) {
			t.Helper()
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			require.NoError(t, err, "GenerateKey must not error")
			writePair(t, dir, earlierReleaseCert(t, key, host, nil), key)
		}, wantReplaced: true},
		{name: "does not warn about a kept P-256 pair issued by an ML-DSA-87 CA", write: func(t *testing.T, dir string) {
			t.Helper()
			caKey, err := mldsa.GenerateKey(mldsa.MLDSA87())
			require.NoError(t, err, "GenerateKey must not error")
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			require.NoError(t, err, "GenerateKey must not error")
			writePair(t, dir, newCert(t, key, "example", newCert(t, caKey, "example CA", nil, nil), caKey), key)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not parallel: captureLogs sets the process-wide log config and hook, and t.Chdir changes the working directory
			dir := t.TempDir()
			if tc.inSubdirectory != "" {
				dir = filepath.Join(dir, tc.inSubdirectory)
				require.NoError(t, os.Mkdir(dir, 0o700), "Mkdir must not error")
			}
			tc.write(t, dir)
			certDir := dir
			if tc.inWorkingDir {
				t.Chdir(dir)
				certDir = ""
			}
			before, err := os.ReadFile(filepath.Join(dir, "cert.pem"))
			require.NoError(t, err, "ReadFile must not error")
			logged := captureLogs(t)
			require.NoError(t, CheckCerts(certDir), "CheckCerts must not error")
			after, err := os.ReadFile(filepath.Join(dir, "cert.pem"))
			require.NoError(t, err, "ReadFile must not error")
			if tc.wantReplaced {
				assert.NotEqual(t, before, after, "CheckCerts should replace the certificate")
			} else {
				assert.Equal(t, before, after, "CheckCerts should keep the certificate")
			}
			if tc.wantReplaced {
				assert.Equal(t, "[WARN] LOG gRPC certificate is signed with ECDSA-SHA256, regenerating it with ML-DSA-87. Copy the new cert.pem to any remote gRPC clients\n\n[INFO] LOG gRPC TLS key.pem and cert.pem files written to "+certDir+"\n\n", logged.String(), "CheckCerts should warn once on the global logger that it replaces the certificate, then report the new pair")
				return
			}
			if tc.wantAlgorithm == "" {
				assert.Equal(t, "[INFO] LOG gRPC TLS certificate and key files exist, will use them.\n", logged.String(), "CheckCerts should use the pair without a warning")
				return
			}
			assert.Equal(t, "[WARN] LOG gRPC certificate is signed with "+tc.wantAlgorithm+" rather than ML-DSA-87. Remove "+filepath.Join(certDir, "cert.pem")+" and "+filepath.Join(certDir, "key.pem")+" and restart to generate an ML-DSA-87 pair naming localhost and this host's name, then copy the new cert.pem to any remote gRPC clients\n\n[INFO] LOG gRPC TLS certificate and key files exist, will use them.\n", logged.String(), "CheckCerts should warn once on the global logger that the certificate is not signed with ML-DSA-87, then use the pair")
		})
	}
}

package grpcclient

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io/fs"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/gctrpc/grpcserver"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/resolver/manual"
)

// probeScheme names a resolver which reports the options each connection builds it with on probeBuildOptions
const probeScheme = "grpcclient-probe"

var probeBuildOptions = make(chan resolver.BuildOptions, 1)

// resolver.Register may only be called during initialisation
func init() {
	probe := manual.NewBuilderWithScheme(probeScheme)
	probe.BuildCallback = func(_ resolver.Target, _ resolver.ClientConn, opts resolver.BuildOptions) {
		select {
		case probeBuildOptions <- opts:
		default:
		}
	}
	resolver.Register(probe)
}

// selfSignedCert returns a self-signed CA certificate for key naming localhost
func selfSignedCert(t *testing.T, key crypto.Signer) []byte {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{Organization: []string{"example"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		DNSNames:              []string{"localhost"},
	}
	derBytes, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	require.NoError(t, err, "CreateCertificate must not error")
	return derBytes
}

// issuedCert returns a certificate for key naming localhost, issued by a CA whose key is caKey
func issuedCert(t *testing.T, key, caKey crypto.Signer) []byte {
	t.Helper()
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{Organization: []string{"example CA"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{Organization: []string{"example"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		DNSNames:     []string{"localhost"},
	}
	derBytes, err := x509.CreateCertificate(rand.Reader, template, ca, key.Public(), caKey)
	require.NoError(t, err, "CreateCertificate must not error")
	return derBytes
}

// withUnrecognisedSignatureAlgorithm returns der with its SHA256-RSA signature algorithm identifiers changed to
// SHA224-RSA, which x509 does not recognise
func withUnrecognisedSignatureAlgorithm(t *testing.T, der []byte) []byte {
	t.Helper()
	sha256WithRSA := []byte{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x0b}
	sha224WithRSA := []byte{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x0e}
	require.Equal(t, 2, bytes.Count(der, sha256WithRSA), "certificate must name its signature algorithm twice")
	changed := bytes.ReplaceAll(der, sha256WithRSA, sha224WithRSA)
	cert, err := x509.ParseCertificate(changed)
	require.NoError(t, err, "ParseCertificate must not error")
	require.Equal(t, x509.UnknownSignatureAlgorithm, cert.SignatureAlgorithm, "x509 must not recognise the signature algorithm")
	return changed
}

// writeCertFile writes blocks to cert.pem in a new directory and returns its path
func writeCertFile(t *testing.T, blocks ...*pem.Block) string {
	t.Helper()
	var pemData bytes.Buffer
	for _, block := range blocks {
		require.NoError(t, pem.Encode(&pemData, block), "pem.Encode must not error")
	}
	certFile := filepath.Join(t.TempDir(), "cert.pem")
	require.NoError(t, os.WriteFile(certFile, pemData.Bytes(), 0o600), "WriteFile must not error")
	return certFile
}

func TestNew(t *testing.T) {
	t.Parallel()

	t.Run("missing certificate file", func(t *testing.T) {
		t.Parallel()
		_, err := New("localhost:9052", filepath.Join(t.TempDir(), "cert.pem"), "user", "pass")
		assert.ErrorIs(t, err, fs.ErrNotExist, "New should return the certificate read error")
	})

	t.Run("certificate file without a certificate", func(t *testing.T) {
		t.Parallel()
		certFile := filepath.Join(t.TempDir(), "cert.pem")
		require.NoError(t, os.WriteFile(certFile, []byte("not a certificate"), 0o600), "WriteFile must not error")
		_, err := New("localhost:9052", certFile, "user", "pass")
		assert.Error(t, err, "New should reject a file without a certificate")
	})

	for _, tc := range []struct {
		name      string
		writeCert func(t *testing.T) string
	}{
		{name: "valid certificate", writeCert: func(t *testing.T) string {
			t.Helper()
			srv := httptest.NewTLSServer(http.NotFoundHandler())
			t.Cleanup(srv.Close)
			return writeCertFile(t, &pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		}},
		{name: "valid generated certificate", writeCert: func(t *testing.T) string {
			t.Helper()
			tlsDir := t.TempDir()
			require.NoError(t, grpcserver.GenerateCert(tlsDir), "GenerateCert must not error")
			return filepath.Join(tlsDir, "cert.pem")
		}},
		{name: "valid ECDSA P-256 certificate", writeCert: func(t *testing.T) string {
			t.Helper()
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			require.NoError(t, err, "GenerateKey must not error")
			return writeCertFile(t, &pem.Block{Type: "CERTIFICATE", Bytes: selfSignedCert(t, key)})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, err := New("localhost:9052", tc.writeCert(t), "user", "pass")
			require.NoError(t, err, "New must not error")
			assert.Equal(t, "localhost:9052", conn.Target(), "New should connect to the given target")
			assert.NoError(t, conn.Close(), "Close should not error")
		})
	}

	t.Run("skips the service config lookup", func(t *testing.T) {
		t.Parallel()
		tlsDir := t.TempDir()
		require.NoError(t, grpcserver.GenerateCert(tlsDir), "GenerateCert must not error")
		conn, err := New(probeScheme+":///localhost:9052", filepath.Join(tlsDir, "cert.pem"), "user", "pass")
		require.NoError(t, err, "New must not error")
		t.Cleanup(func() { assert.NoError(t, conn.Close(), "Close should not error") })
		conn.Connect()
		select {
		case opts := <-probeBuildOptions:
			assert.True(t, opts.DisableServiceConfig, "New should disable the resolver's service config lookup")
		case <-time.After(10 * time.Second):
			assert.Fail(t, "the connection should build its resolver")
		}
	})
}

func TestCheckCertificateAlgorithm(t *testing.T) {
	t.Parallel()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err, "GenerateKey must not error")
	p256Key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	mldsa65Key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	require.NoError(t, err, "GenerateKey must not error")
	mldsa87Key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	require.NoError(t, err, "GenerateKey must not error")
	rsaCert := selfSignedCert(t, rsaKey)
	p256Cert := selfSignedCert(t, p256Key)
	mldsa87Block := &pem.Block{Type: "CERTIFICATE", Bytes: selfSignedCert(t, mldsa87Key)}

	t.Run("generated certificate", func(t *testing.T) {
		t.Parallel()
		tlsDir := t.TempDir()
		require.NoError(t, grpcserver.GenerateCert(tlsDir), "GenerateCert must not error")
		assert.NoError(t, CheckCertificateAlgorithm(filepath.Join(tlsDir, "cert.pem")), "CheckCertificateAlgorithm should accept a generated certificate")
	})

	t.Run("missing certificate file", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, CheckCertificateAlgorithm(filepath.Join(t.TempDir(), "cert.pem")), fs.ErrNotExist, "CheckCertificateAlgorithm should return the certificate read error")
	})

	t.Run("directory", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, CheckCertificateAlgorithm(t.TempDir()), "CheckCertificateAlgorithm should skip a path that is not a regular file")
	})

	t.Run("FIFO", func(t *testing.T) {
		t.Parallel()
		fifo := filepath.Join(t.TempDir(), "cert.pem")
		makeFIFO(t, fifo)
		checked := make(chan error, 1)
		go func() { checked <- CheckCertificateAlgorithm(fifo) }()
		select {
		case err := <-checked:
			assert.NoError(t, err, "CheckCertificateAlgorithm should skip a FIFO")
		case <-time.After(10 * time.Second):
			require.FailNow(t, "CheckCertificateAlgorithm must not wait for a FIFO writer")
		}
	})

	for _, tc := range []struct {
		name          string
		blocks        []*pem.Block
		fileName      string
		symlink       bool
		wantAlgorithm string
	}{
		{name: "ML-DSA-87 certificate", blocks: []*pem.Block{mldsa87Block}},
		{name: "RSA certificate", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: rsaCert}}, wantAlgorithm: "SHA256-RSA"},
		{name: "ECDSA P-256 certificate", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: p256Cert}}, wantAlgorithm: "ECDSA-SHA256"},
		{name: "ECDSA P-256 certificate in a file with a .crt extension", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: p256Cert}}, fileName: "server.crt", wantAlgorithm: "ECDSA-SHA256"},
		{name: "symbolic link to an ECDSA P-256 certificate", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: p256Cert}}, symlink: true, wantAlgorithm: "ECDSA-SHA256"},
		{name: "ML-DSA-65 certificate", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: selfSignedCert(t, mldsa65Key)}}, wantAlgorithm: "ML-DSA-65"},
		{name: "certificate signed with an algorithm x509 does not recognise", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: withUnrecognisedSignatureAlgorithm(t, rsaCert)}}, wantAlgorithm: "an unrecognised algorithm"},
		{name: "ECDSA P-256 certificate after an ML-DSA-87 one", blocks: []*pem.Block{mldsa87Block, {Type: "CERTIFICATE", Bytes: p256Cert}}, wantAlgorithm: "ECDSA-SHA256"},
		{name: "RSA certificate before an ECDSA P-256 one", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: rsaCert}, {Type: "CERTIFICATE", Bytes: p256Cert}}, wantAlgorithm: "SHA256-RSA"},
		{name: "ECDSA P-256 certificate signed with ML-DSA-87", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: issuedCert(t, p256Key, mldsa87Key)}}},
		{name: "ML-DSA-87 certificate signed with ECDSA P-256", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: issuedCert(t, mldsa87Key, p256Key)}}, wantAlgorithm: "ECDSA-SHA256"},
		{name: "ECDSA P-256 certificate in a block of another type", blocks: []*pem.Block{mldsa87Block, {Type: "TRUSTED CERTIFICATE", Bytes: p256Cert}}},
		{name: "ECDSA P-256 certificate in a block labelled in lower case", blocks: []*pem.Block{mldsa87Block, {Type: "certificate", Bytes: p256Cert}}},
		{name: "ECDSA P-256 certificate block with headers", blocks: []*pem.Block{mldsa87Block, {Type: "CERTIFICATE", Headers: map[string]string{"Comment": "operator"}, Bytes: p256Cert}}},
		{name: "ECDSA P-256 certificate after an RSA one in a block of another type", blocks: []*pem.Block{{Type: "TRUSTED CERTIFICATE", Bytes: rsaCert}, {Type: "CERTIFICATE", Bytes: p256Cert}}, wantAlgorithm: "ECDSA-SHA256"},
		{name: "ECDSA P-256 certificate after an RSA one in a block with headers", blocks: []*pem.Block{{Type: "CERTIFICATE", Headers: map[string]string{"Comment": "operator"}, Bytes: rsaCert}, {Type: "CERTIFICATE", Bytes: p256Cert}}, wantAlgorithm: "ECDSA-SHA256"},
		{name: "unparsable certificate block", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: []byte("not DER")}, mldsa87Block}},
		{name: "unparsable certificate block before an ECDSA P-256 one", blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: []byte("not DER")}, {Type: "CERTIFICATE", Bytes: p256Cert}}, wantAlgorithm: "ECDSA-SHA256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			certFile := writeCertFile(t, tc.blocks...)
			if tc.fileName != "" {
				renamed := filepath.Join(filepath.Dir(certFile), tc.fileName)
				require.NoError(t, os.Rename(certFile, renamed), "Rename must not error")
				certFile = renamed
			}
			if tc.symlink {
				link := filepath.Join(t.TempDir(), "link.pem")
				err := os.Symlink(certFile, link)
				if err != nil && runtime.GOOS == "windows" {
					t.Skipf("Windows needs Developer Mode or administrator rights to create a symbolic link: %v", err)
				}
				require.NoError(t, err, "Symlink must not error")
				certFile = link
			}
			err := CheckCertificateAlgorithm(certFile)
			if tc.wantAlgorithm == "" {
				assert.NoError(t, err, "CheckCertificateAlgorithm should accept certificates New trusts that are signed with ML-DSA-87")
				return
			}
			assert.ErrorIs(t, err, ErrCertificateNotMLDSA87, "CheckCertificateAlgorithm should reject a certificate signed with another algorithm")
			assert.EqualError(t, err, ErrCertificateNotMLDSA87.Error()+": "+certFile+" holds a certificate signed with "+tc.wantAlgorithm+". If the server's cert.pem is not signed with ML-DSA-87, remove its cert.pem and key.pem and restart it to generate an ML-DSA-87 pair. Then use only the server's ML-DSA-87 cert.pem", "CheckCertificateAlgorithm should name the file, the certificate's signature algorithm and how to move to an ML-DSA-87 certificate")
		})
	}
}

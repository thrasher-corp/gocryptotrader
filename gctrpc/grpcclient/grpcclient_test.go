package grpcclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io/fs"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
			certFile := filepath.Join(t.TempDir(), "cert.pem")
			certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
			require.NoError(t, os.WriteFile(certFile, certPEM, 0o600), "WriteFile must not error")
			return certFile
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
			derBytes, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
			require.NoError(t, err, "CreateCertificate must not error")
			certFile := filepath.Join(t.TempDir(), "cert.pem")
			require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes}), 0o600), "WriteFile must not error")
			return certFile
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

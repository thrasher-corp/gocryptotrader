package certificate

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
)

// certificateWithExtensions returns a CA certificate for key, issued in another organisation's name and signed by
// signer, with a non-critical extension holding each of values
func certificateWithExtensions(t *testing.T, key, signer crypto.Signer, values ...[]byte) []byte {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{Organization: []string{"example"}},
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	for i, value := range values {
		template.ExtraExtensions = append(template.ExtraExtensions, pkix.Extension{Id: asn1.ObjectIdentifier{1, 2, 3, i + 1}, Value: value})
	}
	issuer := &x509.Certificate{Subject: pkix.Name{Organization: []string{"example CA"}}}
	derBytes, err := x509.CreateCertificate(rand.Reader, template, issuer, key.Public(), signer)
	require.NoError(t, err, "CreateCertificate must not error")
	return derBytes
}

// selfSignedCertificate returns the certificate template describes for key, signed by key
func selfSignedCertificate(t *testing.T, key crypto.Signer, template *x509.Certificate) []byte {
	t.Helper()
	derBytes, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	require.NoError(t, err, "CreateCertificate must not error")
	return derBytes
}

// encodedCertificate holds the fields of an encoded certificate
type encodedCertificate struct {
	TBSCertificate     asn1.RawValue
	SignatureAlgorithm asn1.RawValue
	SignatureValue     asn1.BitString
}

// reencoded returns the certificate der encodes once edit has changed its fields
func reencoded(t *testing.T, der []byte, edit func(*encodedCertificate)) []byte {
	t.Helper()
	var cert encodedCertificate
	rest, err := asn1.Unmarshal(der, &cert)
	require.NoError(t, err, "Unmarshal must not error")
	require.Empty(t, rest, "Unmarshal must leave no trailing data")
	edit(&cert)
	der, err = asn1.Marshal(cert)
	require.NoError(t, err, "Marshal must not error")
	return der
}

// withSignatureAlgorithm returns the certificate der encodes with both of its signature algorithm identifiers replaced
// by algorithm and its signature left as it was
func withSignatureAlgorithm(t *testing.T, der []byte, algorithm *pkix.AlgorithmIdentifier) []byte {
	t.Helper()
	identifier, err := asn1.Marshal(*algorithm)
	require.NoError(t, err, "Marshal must not error")
	return reencoded(t, der, func(cert *encodedCertificate) {
		require.Equal(t, 1, bytes.Count(cert.TBSCertificate.Bytes, cert.SignatureAlgorithm.FullBytes), "TBSCertificate must hold the signature algorithm identifier once")
		cert.TBSCertificate = asn1.RawValue{Tag: asn1.TagSequence, IsCompound: true, Bytes: bytes.Replace(cert.TBSCertificate.Bytes, cert.SignatureAlgorithm.FullBytes, identifier, 1)}
		cert.SignatureAlgorithm = asn1.RawValue{FullBytes: identifier}
	})
}

// asVersion1 returns the certificate der encodes without its version, which makes it a version 1 certificate, and with
// its signature left as it was. der must have no extensions, since a version 1 certificate cannot hold them
func asVersion1(t *testing.T, der []byte) []byte {
	t.Helper()
	return reencoded(t, der, func(cert *encodedCertificate) {
		tbs, found := bytes.CutPrefix(cert.TBSCertificate.Bytes, []byte{0xa0, 0x03, 0x02, 0x01, 0x02})
		require.True(t, found, "TBSCertificate must begin with version 3")
		cert.TBSCertificate = asn1.RawValue{Tag: asn1.TagSequence, IsCompound: true, Bytes: tbs}
	})
}

func TestWithUnrecognisedSignatureAlgorithm(t *testing.T) {
	t.Parallel()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err, "GenerateKey must not error")
	p256Key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	_, ed25519Key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	sha256WithRSA := []byte{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x0b}
	sha224WithRSA := []byte{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x0e}
	rsaCert := certificateWithExtensions(t, rsaKey, rsaKey)
	sha256WithRSAOID := asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 11}
	sha224WithRSAOID := asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 14}
	layouts := []struct {
		name  string
		spare func(der []byte) []byte
	}{
		{name: "without spare capacity", spare: func([]byte) []byte { return nil }},
		// Spare capacity that starts with a byte neither identifier holds and then names SHA256-RSA shows the helper
		// writing an identifier past the end of the certificate, or reading past it
		{name: "with spare capacity", spare: func(der []byte) []byte { return slices.Concat([]byte{0xa5}, bytes.Repeat(sha256WithRSA, len(der))) }},
	}

	for _, tc := range []struct {
		name string
		der  []byte
	}{
		{name: "certificate signed with SHA256-RSA", der: rsaCert},
		{name: "P-256 certificate signed with SHA256-RSA", der: certificateWithExtensions(t, p256Key, rsaKey)},
		{name: "certificate holding part of SHA256-RSA's identifier in an extension", der: certificateWithExtensions(t, rsaKey, rsaKey, sha256WithRSA[2:])},
		{name: "certificate holding SHA224-RSA's identifier in an extension", der: certificateWithExtensions(t, rsaKey, rsaKey, sha224WithRSA)},
		{name: "certificate signed with SHA256-RSA whose algorithm identifiers have no parameters", der: withSignatureAlgorithm(t, rsaCert, &pkix.AlgorithmIdentifier{Algorithm: sha256WithRSAOID})},
		{name: "certificate signed with SHA256-RSA whose parameters hold part of its identifier", der: withSignatureAlgorithm(t, rsaCert, &pkix.AlgorithmIdentifier{Algorithm: sha256WithRSAOID, Parameters: asn1.RawValue{Tag: asn1.TagOctetString, Bytes: sha256WithRSA[2:]}})},
		{name: "certificate signed with SHA256-RSA whose algorithm identifiers need a long-form length", der: withSignatureAlgorithm(t, rsaCert, &pkix.AlgorithmIdentifier{Algorithm: sha256WithRSAOID, Parameters: asn1.RawValue{Tag: asn1.TagOctetString, Bytes: make([]byte, 120)}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want, err := x509.ParseCertificate(bytes.ReplaceAll(tc.der, sha256WithRSA, sha224WithRSA))
			require.NoError(t, err, "ParseCertificate must not error")
			for _, layout := range layouts {
				t.Run(layout.name, func(t *testing.T) {
					t.Parallel()
					memory := slices.Concat(tc.der, layout.spare(tc.der))
					der := memory[:len(tc.der):len(memory)]
					original := bytes.Clone(memory)
					cert := WithUnrecognisedSignatureAlgorithm(t, der)
					assert.Equal(t, x509.UnknownSignatureAlgorithm, cert.SignatureAlgorithm, "WithUnrecognisedSignatureAlgorithm should name an algorithm x509 does not recognise")
					assert.Equal(t, want, cert, "WithUnrecognisedSignatureAlgorithm should return the certificate with its signature algorithm identifiers changed to SHA224-RSA")
					assert.Equal(t, original, memory, "WithUnrecognisedSignatureAlgorithm should leave the certificate it was given and the memory after it unchanged")
					clear(der)
					assert.Equal(t, want, cert, "WithUnrecognisedSignatureAlgorithm should return a certificate that still equals the changed one once the certificate it was given is cleared")
				})
			}
		})
	}

	for _, tc := range []struct {
		name        string
		der         []byte
		wantFailure string
	}{
		{name: "no certificate", wantFailure: "ParseCertificate must not error"},
		{name: "certificate signed with ECDSA-SHA256", der: certificateWithExtensions(t, p256Key, p256Key), wantFailure: "certificate must be signed with SHA256-RSA"},
		{name: "certificate signed with SHA384-RSA", der: selfSignedCertificate(t, rsaKey, &x509.Certificate{SerialNumber: big.NewInt(1), SignatureAlgorithm: x509.SHA384WithRSA}), wantFailure: "certificate must be signed with SHA256-RSA"},
		{name: "certificate signed with SHA256-RSAPSS", der: selfSignedCertificate(t, rsaKey, &x509.Certificate{SerialNumber: big.NewInt(1), SignatureAlgorithm: x509.SHA256WithRSAPSS}), wantFailure: "certificate must be signed with SHA256-RSA"},
		{name: "certificate naming SHA256-RSA once", der: certificateWithExtensions(t, p256Key, p256Key, sha256WithRSA), wantFailure: "certificate must be signed with SHA256-RSA"},
		{name: "certificate naming SHA256-RSA a third time", der: certificateWithExtensions(t, rsaKey, rsaKey, sha256WithRSA), wantFailure: "certificate must name SHA256-RSA only as its signature algorithm"},
		{name: "certificate naming SHA256-RSA four times", der: certificateWithExtensions(t, rsaKey, rsaKey, sha256WithRSA, sha256WithRSA), wantFailure: "certificate must name SHA256-RSA only as its signature algorithm"},
		{name: "certificate naming SHA256-RSA 258 times", der: certificateWithExtensions(t, rsaKey, rsaKey, bytes.Repeat(sha256WithRSA, 256)), wantFailure: "certificate must name SHA256-RSA only as its signature algorithm"},
		{name: "certificate whose signature ends with SHA256-RSA's identifier", der: slices.Concat(rsaCert[:len(rsaCert)-len(sha256WithRSA)], sha256WithRSA), wantFailure: "certificate must name SHA256-RSA only as its signature algorithm"},
		{name: "version 1 certificate whose serial number is SHA256-RSA's identifier", der: asVersion1(t, selfSignedCertificate(t, rsaKey, &x509.Certificate{SerialNumber: new(big.Int).SetBytes(sha256WithRSA)})), wantFailure: "certificate must name SHA256-RSA only as its signature algorithm"},
		{name: "certificate signed with SHA256-RSA whose parameters name SHA256-RSA", der: withSignatureAlgorithm(t, rsaCert, &pkix.AlgorithmIdentifier{Algorithm: sha256WithRSAOID, Parameters: asn1.RawValue{FullBytes: sha256WithRSA}}), wantFailure: "certificate must name SHA256-RSA only as its signature algorithm"},
		{name: "certificate with extensions identified by SHA256-RSA and SHA224-RSA", der: selfSignedCertificate(t, rsaKey, &x509.Certificate{SerialNumber: big.NewInt(1), ExtraExtensions: []pkix.Extension{{Id: sha256WithRSAOID}, {Id: sha224WithRSAOID}}}), wantFailure: "certificate must name SHA256-RSA only as its signature algorithm"},
		{name: "certificate already naming SHA224-RSA", der: bytes.ReplaceAll(rsaCert, sha256WithRSA, sha224WithRSA), wantFailure: "certificate must be signed with SHA256-RSA"},
		{name: "certificate signed with SHA224-RSA naming SHA256-RSA twice outside its signature algorithm", der: withSignatureAlgorithm(t, certificateWithExtensions(t, rsaKey, rsaKey, sha256WithRSA, sha256WithRSA), &pkix.AlgorithmIdentifier{Algorithm: sha224WithRSAOID, Parameters: asn1.NullRawValue}), wantFailure: "certificate must be signed with SHA256-RSA"},
		{name: "certificate signed with SHA224-RSA whose parameters name SHA256-RSA", der: withSignatureAlgorithm(t, rsaCert, &pkix.AlgorithmIdentifier{Algorithm: sha224WithRSAOID, Parameters: asn1.RawValue{FullBytes: sha256WithRSA}}), wantFailure: "certificate must be signed with SHA256-RSA"},
		{name: "certificate whose signature algorithm identifiers differ", der: bytes.Replace(rsaCert, sha256WithRSA, sha224WithRSA, 1), wantFailure: "ParseCertificate must not error"},
		{name: "PEM-encoded certificate", der: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rsaCert}), wantFailure: "ParseCertificate must not error"},
		{name: "base64-encoded certificate", der: []byte(base64.StdEncoding.EncodeToString(rsaCert)), wantFailure: "ParseCertificate must not error"},
		{name: "RSA certificate signed with ECDSA-SHA256 naming SHA256-RSA twice outside its signature algorithm", der: certificateWithExtensions(t, rsaKey, p256Key, sha256WithRSA, sha256WithRSA), wantFailure: "certificate must be signed with SHA256-RSA"},
		{name: "P-256 certificate signed with ECDSA-SHA256 naming SHA256-RSA twice outside its signature algorithm", der: certificateWithExtensions(t, p256Key, p256Key, sha256WithRSA, sha256WithRSA), wantFailure: "certificate must be signed with SHA256-RSA"},
		{name: "RSA certificate signed with Ed25519 naming SHA256-RSA twice outside its signature algorithm", der: certificateWithExtensions(t, rsaKey, ed25519Key, sha256WithRSA, sha256WithRSA), wantFailure: "certificate must be signed with SHA256-RSA"},
		{name: "unparsable certificate naming SHA256-RSA twice", der: slices.Concat([]byte("not DER"), sha256WithRSA, sha256WithRSA), wantFailure: "ParseCertificate must not error"},
		{name: "two certificates", der: slices.Concat(rsaCert, certificateWithExtensions(t, p256Key, p256Key)), wantFailure: "ParseCertificate must not error"},
		{name: "certificate followed by a zero byte", der: slices.Concat(rsaCert, []byte{0}), wantFailure: "ParseCertificate must not error"},
		{name: "certificate followed by a line feed", der: slices.Concat(rsaCert, []byte("\n")), wantFailure: "ParseCertificate must not error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, layout := range layouts {
				t.Run(layout.name, func(t *testing.T) {
					t.Parallel()
					memory := slices.Concat(tc.der, layout.spare(tc.der))
					der := memory[:len(tc.der):len(memory)]
					original := bytes.Clone(memory)
					failures := testutils.RecordFailures(t, func(tb testing.TB) {
						tb.Helper()
						WithUnrecognisedSignatureAlgorithm(tb, der)
						require.Fail(tb, "WithUnrecognisedSignatureAlgorithm must stop the test")
					})
					require.Len(t, failures, 1, "RecordFailures must record exactly one failure")
					assert.Contains(t, failures[0], tc.wantFailure, "WithUnrecognisedSignatureAlgorithm should report why it cannot change the certificate")
					assert.Equal(t, original, memory, "WithUnrecognisedSignatureAlgorithm should leave the certificate it was given and the memory after it unchanged")
				})
			}
		})
	}
}

package grpcserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common/file"
	"github.com/thrasher-corp/gocryptotrader/log"
)

const certOrganisation = "gocryptotrader"

var (
	errCertExpired     = errors.New("gRPC TLS certificate has expired")
	errCertDataIsNil   = errors.New("gRPC TLS certificate PEM data is nil")
	errCertTypeInvalid = errors.New("gRPC TLS certificate type is invalid")
)

// CheckCerts verifies the gRPC TLS certificate and key in certDir, generating a new pair when either is missing, the
// certificate has expired or it has the shape of the P-256 certificates earlier releases generated for this host, and
// warns when it keeps a certificate not signed with ML-DSA-87
func CheckCerts(certDir string) error {
	certFile := filepath.Join(certDir, "cert.pem")
	keyFile := filepath.Join(certDir, "key.pem")

	if !file.Exists(certFile) || !file.Exists(keyFile) {
		log.Warnln(log.Global, "gRPC certificate/key file missing, recreating...")
		return GenerateCert(certDir)
	}

	pemData, err := os.ReadFile(certFile)
	if err != nil {
		return fmt.Errorf("unable to open TLS cert file: %w", err)
	}

	cert, err := verifyCert(pemData)
	if err != nil {
		if !errors.Is(err, errCertExpired) {
			return err
		}
		log.Warnln(log.Global, "gRPC certificate has expired, regenerating...")
		return GenerateCert(certDir)
	}

	if generatedWithOutdatedKey(cert) {
		log.Warnf(log.Global, "gRPC certificate is signed with %s, regenerating it with ML-DSA-87. Copy the new cert.pem to any remote gRPC clients\n", cert.SignatureAlgorithm)
		return GenerateCert(certDir)
	}

	if cert.SignatureAlgorithm != x509.MLDSA87 {
		algorithm := cert.SignatureAlgorithm.String()
		if cert.SignatureAlgorithm == x509.UnknownSignatureAlgorithm {
			algorithm = "an unrecognised algorithm"
		}
		log.Warnf(log.Global, "gRPC certificate is signed with %s rather than ML-DSA-87. Remove %s and %s and restart to generate an ML-DSA-87 pair naming localhost and this host's name, then copy the new cert.pem to any remote gRPC clients\n", algorithm, certFile, keyFile)
	}

	log.Infoln(log.Global, "gRPC TLS certificate and key files exist, will use them.")
	return nil
}

func verifyCert(pemData []byte) (*x509.Certificate, error) {
	pemBlock, _ := pem.Decode(pemData)
	if pemBlock == nil {
		return nil, errCertDataIsNil
	}

	if pemBlock.Type != "CERTIFICATE" {
		return nil, errCertTypeInvalid
	}

	cert, err := x509.ParseCertificate(pemBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("unable to parse TLS certificate: %w", err)
	}

	if time.Now().After(cert.NotAfter) {
		return nil, errCertExpired
	}
	return cert, nil
}

// generatedWithOutdatedKey reports whether cert has the shape of the P-256 certificates earlier releases generated for
// this host: signed with its own P-256 key for GoCryptoTrader's organisation alone, with no DNS name but this host and
// localhost and no IP address but 127.0.0.1 and ::1
func generatedWithOutdatedKey(cert *x509.Certificate) bool {
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() || !slices.Equal(cert.Subject.Organization, []string{certOrganisation}) ||
		cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) != nil {
		return false
	}
	host, err := os.Hostname()
	return err == nil &&
		!slices.ContainsFunc(cert.DNSNames, func(name string) bool { return name != host && name != "localhost" }) &&
		!slices.ContainsFunc(cert.IPAddresses, func(ip net.IP) bool { return !ip.Equal(net.IPv4(127, 0, 0, 1)) && !ip.Equal(net.IPv6loopback) })
}

// GenerateCert writes a new self-signed ML-DSA-87 certificate and its key to cert.pem and key.pem in targetDir
func GenerateCert(targetDir string) error {
	privKey, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		return fmt.Errorf("failed to generate ML-DSA-87 private key: %w", err)
	}

	serialNumberLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serialNumber, err := rand.Int(rand.Reader, serialNumberLimit)
	if err != nil {
		return fmt.Errorf("failed to generate serial number: %w", err)
	}

	host, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("failed to get hostname: %w", err)
	}

	dnsNames := []string{host}
	if host != "localhost" {
		dnsNames = append(dnsNames, "localhost")
	}

	template := x509.Certificate{
		SerialNumber: serialNumber,
		Subject: pkix.Name{
			Organization: []string{certOrganisation},
			CommonName:   host,
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour * 24 * 365),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{
			net.ParseIP("127.0.0.1"),
			net.ParseIP("::1"),
		},
		DNSNames: dnsNames,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, privKey.PublicKey(), privKey)
	if err != nil {
		return fmt.Errorf("failed to create certificate: %w", err)
	}

	certData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	if certData == nil {
		return errors.New("cert data is nil")
	}

	b, err := x509.MarshalPKCS8PrivateKey(privKey)
	if err != nil {
		return fmt.Errorf("failed to marshal ML-DSA-87 private key: %w", err)
	}

	keyData := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b})
	if keyData == nil {
		return errors.New("key pem data is nil")
	}

	if err := file.Write(filepath.Join(targetDir, "key.pem"), keyData); err != nil {
		return fmt.Errorf("failed to write key.pem file: %w", err)
	}

	if err := file.Write(filepath.Join(targetDir, "cert.pem"), certData); err != nil {
		return fmt.Errorf("failed to write cert.pem file: %w", err)
	}

	log.Infof(log.Global, "gRPC TLS key.pem and cert.pem files written to %s\n", targetDir)
	return nil
}

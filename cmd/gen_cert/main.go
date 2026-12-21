package main

import (
	"crypto/tls"
	"log"

	"github.com/thrasher-corp/gocryptotrader/gctrpc/grpcserver"
)

func main() {
	if err := grpcserver.GenerateCert("."); err != nil {
		log.Fatalf("failed to generate gRPC TLS certificate: %s", err)
	}
	log.Printf("wrote cert.pem and key.pem files")

	log.Printf("testing tls.LoadX509Keypair..")
	if _, err := tls.LoadX509KeyPair("cert.pem", "key.pem"); err != nil {
		log.Fatal(err)
	}

	log.Printf("ok!")
}

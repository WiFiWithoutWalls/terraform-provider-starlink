package provider

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"time"
)

// testCertPEM / testKeyPEM are a real, ephemeral, self-signed pair generated
// once per test run. Generating them beats embedding a fixture: nothing that
// looks like credential material ever lands in the repository, and the PEM
// handling is exercised against genuinely well-formed input.
var testCertPEM, testKeyPEM, testOtherCertPEM = mustGenerateCertPair()

func mustGenerateCertPair() (string, string, string) {
	cert, key := generateSelfSigned("portal.wifiwithoutwalls.com")
	other, _ := generateSelfSigned("other.wifiwithoutwalls.com")
	return cert, key, other
}

func generateSelfSigned(commonName string) (certPEM, keyPEM string) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		DNSNames:     []string{commonName},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}

	var certBuf, keyBuf bytes.Buffer
	if err := pem.Encode(&certBuf, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		panic(err)
	}
	if err := pem.Encode(&keyBuf, &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	}); err != nil {
		panic(err)
	}
	return certBuf.String(), keyBuf.String()
}

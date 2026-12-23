package boxtls

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"time"
)

const time1h = time.Hour

// loadPairFiles reads a certificate chain and key from disk; see loadPair.
func loadPairFiles(certPath, keyPath string) (tls.Certificate, *x509.Certificate, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return loadPair(certPEM, keyPEM)
}

// loadPair builds a tls.Certificate from a PEM chain and key, whatever order
// the chain is in. tls.X509KeyPair insists the server certificate comes
// first; a chain pasted root-first (as one got into production) then fails
// with "private key does not match public key". Here the certificate that
// matches the key is found and put first, followed by the intermediates.
// Self-signed roots are dropped: a client either already trusts the root or
// cannot be helped by receiving it.
func loadPair(certPEM, keyPEM []byte) (tls.Certificate, *x509.Certificate, error) {
	key, err := parseKeyPEM(keyPEM)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certs, err := parseCertsPEM(certPEM)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	leaf, rest, err := orderChain(certs, key.Public())
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	out := tls.Certificate{PrivateKey: key, Leaf: leaf, Certificate: [][]byte{leaf.Raw}}
	for _, c := range rest {
		out.Certificate = append(out.Certificate, c.Raw)
	}
	return out, leaf, nil
}

// orderChain finds the certificate for pub and returns it with the other
// certificates that sign the chain upwards — intermediates first, then the
// root. The root goes along: a self-signed issuer is the only certificate
// that lets a client which already trusts the root by name still verify
// without fetching anything, and Claude Desktop's agent refuses a chain
// whose issuer is missing (UNABLE_TO_VERIFY_LEAF_SIGNATURE) even when the
// app itself passes the connection test.
func orderChain(certs []*x509.Certificate, pub crypto.PublicKey) (*x509.Certificate, []*x509.Certificate, error) {
	var leaf *x509.Certificate
	var others []*x509.Certificate
	for _, c := range certs {
		if leaf == nil && publicKeysEqual(c.PublicKey, pub) {
			leaf = c
			continue
		}
		others = append(others, c)
	}
	if leaf == nil {
		return nil, nil, errors.New("none of the certificates matches the private key")
	}
	// Walk up: each next certificate is the issuer of the previous one.
	var ordered []*x509.Certificate
	cur := leaf
	for len(others) > 0 {
		idx := -1
		for i, c := range others {
			if cur.CheckSignatureFrom(c) == nil {
				idx = i
				break
			}
		}
		if idx < 0 {
			break
		}
		cur = others[idx]
		ordered = append(ordered, cur)
		others = append(others[:idx], others[idx+1:]...)
	}
	// Anything unplaced still goes along; a client may find a use for it.
	return leaf, append(ordered, others...), nil
}

func parseCertsPEM(b []byte) ([]*x509.Certificate, error) {
	var out []*x509.Certificate
	for {
		var block *pem.Block
		block, b = pem.Decode(b)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("certificate: %w", err)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("no certificate found (expected PEM: -----BEGIN CERTIFICATE-----)")
	}
	return out, nil
}

func parseCertPEM(b []byte) (*x509.Certificate, error) {
	certs, err := parseCertsPEM(b)
	if err != nil {
		return nil, err
	}
	return certs[0], nil
}

// parseKeyPEM accepts PKCS#8, PKCS#1 RSA and SEC 1 EC keys, the forms CAs
// and tools hand out. Encrypted keys are refused with a hint.
func parseKeyPEM(b []byte) (crypto.Signer, error) {
	for {
		var block *pem.Block
		block, b = pem.Decode(b)
		if block == nil {
			return nil, errors.New("no private key found (expected PEM: -----BEGIN PRIVATE KEY-----)")
		}
		switch block.Type {
		case "ENCRYPTED PRIVATE KEY":
			return nil, errors.New("the private key is password-protected; export it without a password")
		case "PRIVATE KEY":
			k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if err != nil {
				return nil, err
			}
			s, ok := k.(crypto.Signer)
			if !ok {
				return nil, errors.New("unsupported private key type")
			}
			return s, nil
		case "RSA PRIVATE KEY":
			return x509.ParsePKCS1PrivateKey(block.Bytes)
		case "EC PRIVATE KEY":
			return x509.ParseECPrivateKey(block.Bytes)
		}
	}
}

func publicKeysEqual(a, b crypto.PublicKey) bool {
	type equaler interface{ Equal(crypto.PublicKey) bool }
	switch k := a.(type) {
	case *rsa.PublicKey, *ecdsa.PublicKey, ed25519.PublicKey:
		return k.(equaler).Equal(b)
	}
	return false
}

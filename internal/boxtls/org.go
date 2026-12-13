package boxtls

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
)

// CSRRequest is what the admin fills in to ask the organisation's IT for a
// certificate.
type CSRRequest struct {
	// Names are DNS names and/or IP addresses; the first DNS name (or the
	// first address) becomes the common name.
	Names        []string
	Organization string
}

// CreateCSR makes a new private key and a certificate signing request for
// it. The key never leaves the box; the request goes to IT, who sign it with
// the organisation's CA. Nothing live changes until InstallOrg. A new
// request replaces an unanswered one.
//
// RSA 3072: every enterprise CA accepts RSA, including Active Directory
// Certificate Services templates that predate ECDSA, and 3072 bits meets
// current guidance where 2048 no longer does.
func (m *Manager) CreateCSR(req CSRRequest) ([]byte, error) {
	if m.envMode() {
		return nil, errEnvManaged
	}
	var dns []string
	var ips []net.IP
	for _, n := range req.Names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" {
			continue
		}
		if ip := net.ParseIP(n); ip != nil {
			ips = append(ips, ip)
			continue
		}
		if strings.ContainsAny(n, " /:") {
			return nil, fmt.Errorf("%q is not a valid host name", n)
		}
		dns = append(dns, n)
	}
	if len(dns) == 0 && len(ips) == 0 {
		return nil, errors.New("add at least one name or address the certificate should cover")
	}
	cn := ""
	if len(dns) > 0 {
		cn = dns[0]
	} else {
		cn = ips[0].String()
	}
	subject := pkix.Name{CommonName: cn}
	if o := strings.TrimSpace(req.Organization); o != "" {
		subject.Organization = []string{o}
	}
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:     subject,
		DNSNames:    dns,
		IPAddresses: ips,
	}, key)
	if err != nil {
		return nil, err
	}
	csrPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
	keyPEM, err := marshalKeyPEM(key)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := os.MkdirAll(m.opts.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(m.path(fileOrgCSRKey), keyPEM, 0o600); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(m.path(fileOrgCSR), csrPEM, 0o644); err != nil {
		return nil, err
	}
	m.refreshStatusLocked()
	return csrPEM, nil
}

// PendingCSR is the unanswered signing request, if any.
func (m *Manager) PendingCSR() ([]byte, bool) {
	b, err := os.ReadFile(m.path(fileOrgCSR))
	if err != nil || len(b) == 0 {
		return nil, false
	}
	if _, err := os.Stat(m.path(fileOrgCSRKey)); err != nil {
		return nil, false
	}
	return b, true
}

// CancelCSR forgets the unanswered request and its key.
func (m *Manager) CancelCSR() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range []string{fileOrgCSR, fileOrgCSRKey} {
		if err := os.Remove(m.path(f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	m.refreshStatusLocked()
	return nil
}

// InstallOrg makes an organisation certificate live. certPEM is the
// certificate, optionally with its chain, in any order. keyPEM is its
// private key; empty means the key of the pending signing request.
func (m *Manager) InstallOrg(certPEM, keyPEM []byte) error {
	if m.envMode() {
		return errEnvManaged
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	usedPending := false
	if len(strings.TrimSpace(string(keyPEM))) == 0 {
		b, err := os.ReadFile(m.path(fileOrgCSRKey))
		if err != nil {
			return errors.New("no private key given and no signing request is pending: paste the key, or create a request first")
		}
		keyPEM, usedPending = b, true
	}
	c, leaf, err := loadPair(certPEM, keyPEM)
	if err != nil {
		if usedPending {
			return fmt.Errorf("this certificate does not belong to the pending request: %w", err)
		}
		return err
	}
	now := m.opts.Now()
	if now.Before(leaf.NotBefore) {
		return fmt.Errorf("the certificate is not valid until %s", leaf.NotBefore.Format("2 Jan 2006"))
	}
	if !now.Before(leaf.NotAfter) {
		return fmt.Errorf("the certificate expired on %s", leaf.NotAfter.Format("2 Jan 2006"))
	}
	if leaf.IsCA {
		return errors.New("this is a CA certificate; upload the server certificate the CA issued")
	}
	if len(leaf.ExtKeyUsage) > 0 && !hasServerAuth(leaf) {
		return errors.New("the certificate is not issued for server authentication (TLS Web Server Authentication)")
	}
	if len(leaf.DNSNames) == 0 && len(leaf.IPAddresses) == 0 {
		return errors.New("the certificate lists no names or addresses (Subject Alternative Name); clients will refuse it")
	}

	// Store the chain in the order it will be served, so the file on disk
	// is what a person inspecting it expects.
	var chain []byte
	for _, der := range c.Certificate {
		chain = append(chain, pemCert(der)...)
	}
	signer, ok := c.PrivateKey.(crypto.Signer)
	if !ok {
		return errors.New("unsupported private key type")
	}
	keyOut, err := marshalKeyPEM(signer)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(m.path(fileOrgKey), keyOut, 0o600); err != nil {
		return err
	}
	if err := writeFileAtomic(m.path(fileOrgCert), chain, 0o644); err != nil {
		return err
	}
	if err := m.opts.Settings.SetSetting(settingSource, string(SourceOrg)); err != nil {
		return err
	}
	if usedPending {
		_ = os.Remove(m.path(fileOrgCSR))
		_ = os.Remove(m.path(fileOrgCSRKey))
	}
	m.swap(SourceOrg, c, leaf, "")
	return nil
}

func hasServerAuth(c *x509.Certificate) bool {
	for _, u := range c.ExtKeyUsage {
		if u == x509.ExtKeyUsageServerAuth || u == x509.ExtKeyUsageAny {
			return true
		}
	}
	return false
}

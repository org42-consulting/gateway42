package boxtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memSettings struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSettings) Setting(k string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	return v, ok, nil
}

func (s *memSettings) SetSetting(k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[k] = v
	return nil
}

type fixture struct {
	dir      string
	settings *memSettings
	names    Names
	now      time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return &fixture{
		dir:      t.TempDir(),
		settings: &memSettings{},
		names: Names{
			DNS: []string{"localhost", "box1.local"},
			IPs: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.168.1.50")},
		},
		now: time.Now(),
	}
}

func (f *fixture) manager() *Manager {
	return New(Options{
		Dir:      f.dir,
		Settings: f.settings,
		Discover: func() Names { return f.names },
		Now:      func() time.Time { return f.now },
	})
}

func mustLoad(t *testing.T, m *Manager) {
	t.Helper()
	if err := m.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

func caPool(t *testing.T, m *Manager) *x509.CertPool {
	t.Helper()
	b, ok := m.CACertPEM()
	if !ok {
		t.Fatal("no box CA")
	}
	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM(b) {
		t.Fatal("box CA does not parse")
	}
	return p
}

func liveLeaf(t *testing.T, m *Manager) *x509.Certificate {
	t.Helper()
	c, err := m.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.Leaf
}

// The default: a box CA is created and the live certificate verifies against
// it for every name and address the box answers to.
func TestBoxCertificateVerifiesForEveryName(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)

	if got := m.Status().Source; got != SourceBox {
		t.Fatalf("source = %s, want box", got)
	}
	pool := caPool(t, m)
	leaf := liveLeaf(t, m)
	for _, name := range []string{"localhost", "box1.local", "127.0.0.1", "192.168.1.50"} {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool, CurrentTime: f.now}); err != nil {
			t.Errorf("verify %s: %v", name, err)
		}
	}
	if leaf.NotAfter.Sub(leaf.NotBefore) > appleMaxLeaf {
		t.Errorf("leaf valid %v, more than Apple accepts", leaf.NotAfter.Sub(leaf.NotBefore))
	}
	info, err := os.Stat(filepath.Join(f.dir, fileCAKey))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("CA key mode = %v (err %v), want 0600", info.Mode().Perm(), err)
	}
}

// The CA's name constraints are what make it safe to ask customers to trust
// it: a certificate for a public name, even one signed with the CA's own
// key, must not verify.
func TestBoxCACannotVouchForPublicNames(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)
	ca, err := m.ensureCA()
	if err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for _, tc := range []struct {
		dns []string
		ips []net.IP
		ask string
	}{
		{dns: []string{"www.bank.example"}, ask: "www.bank.example"},
		{ips: []net.IP{net.ParseIP("8.8.8.8")}, ask: "8.8.8.8"},
	} {
		der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
			SerialNumber: randomSerial(),
			Subject:      pkix.Name{CommonName: tc.ask},
			NotBefore:    f.now.Add(-time.Hour),
			NotAfter:     f.now.Add(time.Hour),
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			DNSNames:     tc.dns,
			IPAddresses:  tc.ips,
		}, ca.cert, &key.PublicKey, ca.key)
		if err != nil {
			t.Fatal(err)
		}
		forged, _ := x509.ParseCertificate(der)
		if _, err := forged.Verify(x509.VerifyOptions{DNSName: tc.ask, Roots: caPool(t, m), CurrentTime: f.now}); err == nil {
			t.Errorf("a certificate for %s signed by the box CA verified; name constraints are missing", tc.ask)
		}
	}
}

// Name constraints only cover DNS names and addresses. The CA must also be
// limited to TLS server use, and to no email or URI names, so a stolen key
// cannot mint, say, a trusted email-signing certificate either.
func TestBoxCACannotVouchForOtherUses(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)
	ca, err := m.ensureCA()
	if err != nil {
		t.Fatal(err)
	}
	if len(ca.cert.ExtKeyUsage) != 1 || ca.cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Errorf("CA extended key usage = %v, want server auth only", ca.cert.ExtKeyUsage)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	issue := func(tmpl *x509.Certificate) *x509.Certificate {
		tmpl.SerialNumber = randomSerial()
		tmpl.NotBefore, tmpl.NotAfter = f.now.Add(-time.Hour), f.now.Add(time.Hour)
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := x509.ParseCertificate(der)
		return c
	}
	pool := caPool(t, m)

	mail := issue(&x509.Certificate{EmailAddresses: []string{"ceo@bank.example"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection}})
	if _, err := mail.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: f.now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection}}); err == nil {
		t.Error("an email-signing certificate from the box CA verified")
	}
	code := issue(&x509.Certificate{DNSNames: []string{"box1.local"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}})
	if _, err := code.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: f.now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}}); err == nil {
		t.Error("a code-signing certificate from the box CA verified")
	}
	u, _ := url.Parse("https://www.bank.example/")
	uri := issue(&x509.Certificate{URIs: []*url.URL{u}, DNSNames: []string{"box1.local"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	if _, err := uri.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: f.now}); err == nil {
		t.Error("a certificate with a URI name from the box CA verified")
	}
}

func TestBoxCertificateSurvivesRestartUnchanged(t *testing.T) {
	f := newFixture(t)
	m1 := f.manager()
	mustLoad(t, m1)
	m2 := f.manager()
	mustLoad(t, m2)
	if m1.Status().Fingerprint != m2.Status().Fingerprint {
		t.Error("a restart issued a new certificate although nothing changed")
	}
	if m1.Status().CAFingerprint != m2.Status().CAFingerprint || m1.Status().CAFingerprint == "" {
		t.Error("the CA changed across a restart")
	}
}

// A DHCP lease that moves the box to another address must not break HTTPS:
// the leaf is reissued under the same CA, so devices keep trusting it.
func TestAddressChangeReissuesUnderSameCA(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)
	before := m.Status()

	f.names.IPs = []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("10.0.0.7")}
	m.Refresh()
	after := m.Status()

	if after.Fingerprint == before.Fingerprint {
		t.Fatal("certificate not reissued after the address changed")
	}
	if after.CAFingerprint != before.CAFingerprint {
		t.Fatal("the CA changed; every device would have to trust it again")
	}
	if _, err := liveLeaf(t, m).Verify(x509.VerifyOptions{DNSName: "10.0.0.7", Roots: caPool(t, m), CurrentTime: f.now}); err != nil {
		t.Errorf("new address not covered: %v", err)
	}
}

func TestBoxCertificateRenewsBeforeExpiry(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)
	first := m.Status()

	f.now = first.NotAfter.Add(-renewBefore + time.Hour) // inside the renewal window
	m.Refresh()
	if m.Status().Fingerprint == first.Fingerprint {
		t.Fatal("certificate not renewed inside the renewal window")
	}
	if !m.Status().NotAfter.After(first.NotAfter) {
		t.Error("renewed certificate does not last longer")
	}
}

func TestExtraNamesLimitedToLocalSuffixes(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)

	if err := m.SetExtraNames([]string{"ai.example.com"}); err == nil {
		t.Error("a public name was accepted for the box certificate")
	}
	if err := m.SetExtraNames([]string{"10.1.1.1"}); err == nil {
		t.Error("an address was accepted as an extra name")
	}
	if err := m.SetExtraNames([]string{"AI-Box.lan", " ai-box.lan "}); err != nil {
		t.Fatal(err)
	}
	if got := m.ExtraNames(); len(got) != 1 || got[0] != "ai-box.lan" {
		t.Errorf("extra names = %v", got)
	}
	if _, err := liveLeaf(t, m).Verify(x509.VerifyOptions{DNSName: "ai-box.lan", Roots: caPool(t, m), CurrentTime: f.now}); err != nil {
		t.Errorf("extra name not in the live certificate: %v", err)
	}
}

func TestRegenerateCAReplacesTrust(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)
	old := m.Status().CAFingerprint
	if err := m.RegenerateCA(); err != nil {
		t.Fatal(err)
	}
	if m.Status().CAFingerprint == old {
		t.Fatal("CA not replaced")
	}
	if _, err := liveLeaf(t, m).Verify(x509.VerifyOptions{DNSName: "localhost", Roots: caPool(t, m), CurrentTime: f.now}); err != nil {
		t.Errorf("live certificate not issued by the new CA: %v", err)
	}
}

// ── organisation certificates ─────────────────────────────────────────────────

// testOrgCA stands in for a customer's corporate CA: a root and an
// intermediate, like most enterprise PKIs.
type testOrgCA struct {
	root, inter       *x509.Certificate
	rootKey, interKey *ecdsa.PrivateKey
}

func newTestOrgCA(t *testing.T) *testOrgCA {
	t.Helper()
	o := &testOrgCA{}
	o.rootKey, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	o.interKey, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rootT := &x509.Certificate{SerialNumber: randomSerial(), Subject: pkix.Name{CommonName: "Corp Root"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(10 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, rootT, rootT, &o.rootKey.PublicKey, o.rootKey)
	o.root, _ = x509.ParseCertificate(der)
	interT := &x509.Certificate{SerialNumber: randomSerial(), Subject: pkix.Name{CommonName: "Corp Issuing CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(5 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ = x509.CreateCertificate(rand.Reader, interT, o.root, &o.interKey.PublicKey, o.rootKey)
	o.inter, _ = x509.ParseCertificate(der)
	return o
}

// sign issues a server certificate for a CSR, as IT would.
func (o *testOrgCA) sign(t *testing.T, csrPEM []byte, validFor time.Duration) []byte {
	t.Helper()
	block, _ := pem.Decode(csrPEM)
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		t.Fatalf("CSR does not parse or verify: %v", err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: randomSerial(), Subject: csr.Subject,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(validFor),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    csr.DNSNames, IPAddresses: csr.IPAddresses,
	}, o.inter, csr.PublicKey, o.interKey)
	if err != nil {
		t.Fatal(err)
	}
	return pemCert(der)
}

func (o *testOrgCA) pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(o.root)
	return p
}

func TestOrgCertificateFromSigningRequest(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)
	org := newTestOrgCA(t)

	csrPEM, err := m.CreateCSR(CSRRequest{Names: []string{"ai.corp.example", "192.168.1.50"}, Organization: "Corp"})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Status().PendingCSR {
		t.Error("status does not show the pending request")
	}
	if m.Status().Source != SourceBox {
		t.Error("creating a request changed the live certificate")
	}

	// IT returns root, intermediate and leaf, root first: the order that
	// took the gateway down when pasted into TLS_CERT by hand.
	leafPEM := org.sign(t, csrPEM, 365*24*time.Hour)
	bundle := append(append(pemCert(org.root.Raw), pemCert(org.inter.Raw)...), leafPEM...)
	if err := m.InstallOrg(bundle, nil); err != nil {
		t.Fatalf("InstallOrg: %v", err)
	}

	st := m.Status()
	if st.Source != SourceOrg || st.PendingCSR {
		t.Fatalf("status after install = %+v", st)
	}
	c, _ := m.GetCertificate(nil)
	if len(c.Certificate) != 3 {
		t.Fatalf("served chain has %d certificates, want leaf + intermediate + root", len(c.Certificate))
	}
	inter := x509.NewCertPool()
	inter.AddCert(org.inter)
	if _, err := c.Leaf.Verify(x509.VerifyOptions{DNSName: "ai.corp.example", Roots: org.pool(), Intermediates: inter}); err != nil {
		t.Errorf("served certificate does not verify against the corporate root: %v", err)
	}

	// Survives a restart.
	m2 := f.manager()
	mustLoad(t, m2)
	if m2.Status().Source != SourceOrg || m2.Status().Fingerprint != st.Fingerprint {
		t.Error("the organisation certificate did not survive a restart")
	}
}

func TestOrgCertificateRejections(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)
	org := newTestOrgCA(t)

	if err := m.InstallOrg(pemCert(org.root.Raw), nil); err == nil {
		t.Error("accepted a certificate with no key and no pending request")
	}

	csrPEM, _ := m.CreateCSR(CSRRequest{Names: []string{"ai.corp.example"}})
	otherKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	otherKeyPEM, _ := marshalKeyPEM(otherKey)
	if err := m.InstallOrg(org.sign(t, csrPEM, 24*time.Hour), otherKeyPEM); err == nil ||
		!strings.Contains(err.Error(), "matches the private key") {
		t.Errorf("mismatched key: err = %v", err)
	}

	f.now = time.Now().Add(48 * time.Hour)
	if err := m.InstallOrg(org.sign(t, csrPEM, 24*time.Hour), nil); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("expired certificate: err = %v", err)
	}
	if m.Status().Source != SourceBox {
		t.Error("a rejected upload changed the live certificate")
	}
}

func TestOrgCertificateTooLongForAppleIsFlagged(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)
	org := newTestOrgCA(t)
	csrPEM, _ := m.CreateCSR(CSRRequest{Names: []string{"ai.corp.example"}})
	if err := m.InstallOrg(org.sign(t, csrPEM, 3*365*24*time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.Status().Warning, "825") {
		t.Errorf("warning = %q, want the Apple 825-day limit", m.Status().Warning)
	}
}

// A broken organisation certificate must not take the box off the air: it
// falls back to the box certificate and says why.
func TestBrokenOrgCertificateFallsBackToBox(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)
	org := newTestOrgCA(t)
	csrPEM, _ := m.CreateCSR(CSRRequest{Names: []string{"ai.corp.example"}})
	if err := m.InstallOrg(org.sign(t, csrPEM, 24*time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, fileOrgKey), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	m2 := f.manager()
	mustLoad(t, m2)
	if m2.Status().Source != SourceBox || m2.Status().Problem == "" {
		t.Errorf("status = %+v, want box with a problem explained", m2.Status())
	}
	if err := m2.UseBox(); err != nil || m2.Status().Problem != "" {
		t.Errorf("UseBox: err %v, problem %q", err, m2.Status().Problem)
	}
}

// ── TLS_CERT / TLS_KEY ────────────────────────────────────────────────────────

// The incident of 13 Dec 2026: a fullchain.pem with the root CA first made
// the gateway crash-loop. The same files now load.
func TestEnvPairWithRootFirstLoads(t *testing.T) {
	dir := t.TempDir()
	org := newTestOrgCA(t)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: randomSerial(), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"gw.corp.example"},
	}, org.inter, &key.PublicKey, org.interKey)
	certPath := filepath.Join(dir, "fullchain.pem")
	keyPath := filepath.Join(dir, "key.pem")
	keyPEM, _ := marshalKeyPEM(key)
	os.WriteFile(certPath, append(append(pemCert(org.root.Raw), pemCert(org.inter.Raw)...), pemCert(der)...), 0o600)
	os.WriteFile(keyPath, keyPEM, 0o600)

	m := New(Options{Dir: t.TempDir(), EnvCert: certPath, EnvKey: keyPath, Settings: &memSettings{}})
	mustLoad(t, m)
	if m.Status().Source != SourceEnv || !m.EnvManaged() {
		t.Errorf("status = %+v", m.Status())
	}
	if liveLeaf(t, m).DNSNames[0] != "gw.corp.example" {
		t.Error("wrong certificate served first")
	}
	if err := m.UseBox(); err == nil {
		t.Error("dashboard changes allowed while TLS_CERT/TLS_KEY decide")
	}
}

func TestEnvPairThatDoesNotLoadIsFatal(t *testing.T) {
	m := New(Options{Dir: t.TempDir(), EnvCert: "/nope/cert.pem", EnvKey: "/nope/key.pem", Settings: &memSettings{}})
	if err := m.Load(); err == nil {
		t.Fatal("missing TLS_CERT accepted")
	}
}

// ── end to end ────────────────────────────────────────────────────────────────

// A real handshake against TLSConfig, trusting only the box CA, and a swap
// that the next handshake sees without a restart.
func TestHandshakeAndHotSwap(t *testing.T) {
	f := newFixture(t)
	m := f.manager()
	mustLoad(t, m)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", m.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = c.(*tls.Conn).Handshake(); c.Close() }()
		}
	}()
	dial := func() string {
		t.Helper()
		c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: caPool(t, m), ServerName: "localhost"})
		if err != nil {
			t.Fatalf("handshake: %v", err)
		}
		defer c.Close()
		return Fingerprint(c.ConnectionState().PeerCertificates[0].Raw)
	}
	first := dial()
	if first != m.Status().Fingerprint {
		t.Error("served certificate is not the live one")
	}
	// The wire chain, leaf first: a client that receives only the leaf
	// cannot see its issuer, and Claude Desktop's agent then reports
	// UNABLE_TO_VERIFY_LEAF_SIGNATURE.
	c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: caPool(t, m), ServerName: "localhost"})
	if err != nil {
		t.Fatalf("chain handshake: %v", err)
	}
	n := len(c.ConnectionState().PeerCertificates)
	c.Close()
	if n < 2 {
		t.Errorf("served chain has %d certificates, want leaf + box CA", n)
	}
	f.names.IPs = append(f.names.IPs, net.ParseIP("10.9.9.9"))
	m.Refresh()
	if second := dial(); second == first {
		t.Error("the next handshake still served the old certificate")
	}
}

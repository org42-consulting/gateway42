// Package boxtls owns the gateway's HTTPS certificate.
//
// A Gateway42 box runs inside a customer's network, possibly with no internet
// connection, so no public CA can issue or renew its certificate. There are
// three places the certificate can come from:
//
//   - env: TLS_CERT and TLS_KEY name a certificate the operator manages. It
//     overrides everything else and the dashboard shows it read-only.
//   - org: the customer's organisation signed it with its own CA, whose root
//     its managed devices already trust. The dashboard creates the signing
//     request (CSR) or accepts a certificate and key made elsewhere.
//   - box: the default. The box is its own small CA. Devices trust that CA
//     once, through the public /trust page, and the box then issues and
//     renews its own server certificate without anyone noticing — including
//     when its address changes.
//
// The live certificate sits behind an atomic pointer read by
// tls.Config.GetCertificate, so a renewal or an upload takes effect on the
// next handshake without a restart.
package boxtls

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Source is where the live certificate comes from.
type Source string

const (
	SourceEnv Source = "env"
	SourceBox Source = "box"
	SourceOrg Source = "org"
)

// Settings is the slice of the store the manager needs: the chosen source and
// the extra names survive a restart there.
type Settings interface {
	Setting(key string) (string, bool, error)
	SetSetting(key, value string) error
}

const (
	settingSource     = "tls.source"
	settingExtraNames = "tls.extra_names"
)

// File names inside Options.Dir. Keys are written 0600.
const (
	fileCACert     = "box-ca.pem"
	fileCAKey      = "box-ca-key.pem"
	fileBoxCert    = "box-cert.pem"
	fileBoxKey     = "box-key.pem"
	fileOrgCert    = "org-cert.pem"
	fileOrgKey     = "org-key.pem"
	fileOrgCSR     = "org-request.csr"
	fileOrgCSRKey  = "org-request-key.pem"
	renewBefore    = 30 * 24 * time.Hour
	leafValidity   = 397 * 24 * time.Hour
	caValidity     = 20 * 365 * 24 * time.Hour
	appleMaxLeaf   = 825 * 24 * time.Hour
	maintainPeriod = time.Hour
)

// Names is what a box certificate covers.
type Names struct {
	DNS []string
	IPs []net.IP
}

// Options configures a Manager.
type Options struct {
	// Dir holds the box CA, the box certificate and the organisation's
	// certificate. Created if missing.
	Dir string
	// EnvCert and EnvKey are TLS_CERT and TLS_KEY. Both set means SourceEnv.
	EnvCert, EnvKey string
	Settings        Settings
	// Discover lists the names the box answers to. Defaults to
	// DiscoverNames; tests swap it.
	Discover func() Names
	// Now defaults to time.Now; tests swap it.
	Now func() time.Time
}

// Status describes the live certificate for the dashboard.
type Status struct {
	Source      Source
	DNSNames    []string
	IPs         []string
	Issuer      string
	NotBefore   time.Time
	NotAfter    time.Time
	Fingerprint string // SHA-256 of the live leaf, colon-separated hex
	// CAFingerprint is the box CA's, set whenever a box CA exists: that is
	// the certificate devices are asked to trust.
	CAFingerprint string
	ExtraNames    []string
	PendingCSR    bool
	// Problem explains a fallback, e.g. an organisation certificate that no
	// longer loads and was replaced by the box certificate.
	Problem string
	// Warning flags something that works but may bite: a certificate Apple
	// devices will refuse for being valid too long.
	Warning string
}

// Manager holds the live certificate. Safe for concurrent use.
type Manager struct {
	opts Options

	mu     sync.Mutex // serialises changes; reads go through the atomics
	cert   atomic.Pointer[tls.Certificate]
	status atomic.Pointer[Status]
}

// New returns a Manager; call Load before serving.
func New(opts Options) *Manager {
	if opts.Discover == nil {
		opts.Discover = DiscoverNames
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Manager{opts: opts}
}

// Load picks the source and makes its certificate live. An error means there
// is no usable certificate at all: with TLS_CERT/TLS_KEY set, that pair does
// not load; otherwise the box CA could not be read or created.
func (m *Manager) Load() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadLocked()
}

func (m *Manager) loadLocked() error {
	if m.envMode() {
		c, leaf, err := loadPairFiles(m.opts.EnvCert, m.opts.EnvKey)
		if err != nil {
			return fmt.Errorf("TLS_CERT/TLS_KEY: %w", err)
		}
		m.swap(SourceEnv, c, leaf, "")
		return nil
	}
	if err := os.MkdirAll(m.opts.Dir, 0o700); err != nil {
		return err
	}
	problem := ""
	if m.source() == SourceOrg {
		c, leaf, err := loadPairFiles(m.path(fileOrgCert), m.path(fileOrgKey))
		if err == nil {
			m.swap(SourceOrg, c, leaf, "")
			return nil
		}
		problem = "The organisation certificate could not be loaded (" + err.Error() + "); the box certificate is used instead."
		slog.Error("organisation certificate unusable, falling back to the box certificate", "err", err)
	}
	return m.useBoxLocked(problem)
}

// useBoxLocked makes the box certificate live, creating the CA and issuing
// or renewing the leaf as needed.
func (m *Manager) useBoxLocked(problem string) error {
	ca, err := m.ensureCA()
	if err != nil {
		return fmt.Errorf("box CA: %w", err)
	}
	c, leaf, err := m.ensureLeaf(ca)
	if err != nil {
		return fmt.Errorf("box certificate: %w", err)
	}
	m.swap(SourceBox, c, leaf, problem)
	return nil
}

// Maintain renews the box certificate before it expires or when the box's
// addresses change, and picks up replaced TLS_CERT/TLS_KEY files. It returns
// when ctx is done.
func (m *Manager) Maintain(ctx context.Context) {
	t := time.NewTicker(maintainPeriod)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Refresh()
		}
	}
}

// Refresh runs one maintenance pass. A failure keeps the current
// certificate and is logged.
func (m *Manager) Refresh() {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := m.Status().Fingerprint
	if err := m.loadLocked(); err != nil {
		slog.Error("certificate refresh failed; keeping the current certificate", "err", err)
		return
	}
	if after := m.Status().Fingerprint; after != before {
		slog.Info("HTTPS certificate replaced", "source", m.Status().Source, "fingerprint", after)
	}
}

// GetCertificate is tls.Config.GetCertificate.
func (m *Manager) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c := m.cert.Load()
	if c == nil {
		return nil, errors.New("no certificate loaded")
	}
	return c, nil
}

// TLSConfig returns the server-side TLS configuration backed by the live
// certificate.
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{
		GetCertificate: m.GetCertificate,
		MinVersion:     tls.VersionTLS12,
		NextProtos:     []string{"h2", "http/1.1"},
	}
}

// Status describes the live certificate. Never nil after a successful Load.
func (m *Manager) Status() Status {
	if s := m.status.Load(); s != nil {
		return *s
	}
	return Status{}
}

// EnvManaged reports whether TLS_CERT/TLS_KEY decide the certificate, which
// makes the dashboard's controls read-only.
func (m *Manager) EnvManaged() bool { return m.envMode() }

// CACertPEM is the box CA certificate (never its key), for the trust page.
// False when there is no box CA yet.
func (m *Manager) CACertPEM() ([]byte, bool) {
	b, err := os.ReadFile(m.path(fileCACert))
	if err != nil || len(b) == 0 {
		return nil, false
	}
	return b, true
}

// UseBox switches to the box certificate.
func (m *Manager) UseBox() error {
	if m.envMode() {
		return errEnvManaged
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.opts.Settings.SetSetting(settingSource, string(SourceBox)); err != nil {
		return err
	}
	return m.useBoxLocked("")
}

// RegenerateCA replaces the box CA and its certificate. Every device that
// trusted the old CA has to trust the new one: the dashboard says so before
// calling this.
func (m *Manager) RegenerateCA() error {
	if m.envMode() {
		return errEnvManaged
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range []string{fileCACert, fileCAKey, fileBoxCert, fileBoxKey} {
		if err := os.Remove(m.path(f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if m.source() == SourceOrg {
		// The organisation certificate stays live; only the box CA is new.
		if _, err := m.ensureCA(); err != nil {
			return err
		}
		m.refreshStatusLocked()
		return nil
	}
	return m.useBoxLocked("")
}

// ExtraNames are the names the admin added to the box certificate.
func (m *Manager) ExtraNames() []string {
	v, _, _ := m.opts.Settings.Setting(settingExtraNames)
	return splitNames(v)
}

// SetExtraNames replaces the admin-added names and reissues the box
// certificate when it is live. Each name must fall inside what the box CA
// may sign for (see PermittedName).
func (m *Manager) SetExtraNames(names []string) error {
	if m.envMode() {
		return errEnvManaged
	}
	clean := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" {
			continue
		}
		if net.ParseIP(n) != nil {
			return fmt.Errorf("%q is an address: the box adds its own addresses automatically", n)
		}
		if !PermittedName(n) {
			return fmt.Errorf("%q is outside what the box CA may sign for (names ending in %s); use a certificate from your organisation for other names",
				n, strings.Join(permittedSuffixList(), ", "))
		}
		if !contains(clean, n) {
			clean = append(clean, n)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.opts.Settings.SetSetting(settingExtraNames, strings.Join(clean, ",")); err != nil {
		return err
	}
	if m.source() == SourceBox {
		return m.useBoxLocked("")
	}
	m.refreshStatusLocked()
	return nil
}

var errEnvManaged = errors.New("the certificate is set by TLS_CERT and TLS_KEY; remove them from the service settings to manage it here")

// ── internals ─────────────────────────────────────────────────────────────────

func (m *Manager) envMode() bool { return m.opts.EnvCert != "" && m.opts.EnvKey != "" }

func (m *Manager) path(name string) string { return filepath.Join(m.opts.Dir, name) }

func (m *Manager) source() Source {
	v, _, _ := m.opts.Settings.Setting(settingSource)
	if Source(v) == SourceOrg {
		return SourceOrg
	}
	return SourceBox
}

// swap makes c live and recomputes the status.
func (m *Manager) swap(src Source, c tls.Certificate, leaf *x509.Certificate, problem string) {
	c.Leaf = leaf
	m.cert.Store(&c)
	m.status.Store(m.buildStatus(src, leaf, problem))
}

func (m *Manager) refreshStatusLocked() {
	c := m.cert.Load()
	if c == nil || c.Leaf == nil {
		return
	}
	old := m.Status()
	m.status.Store(m.buildStatus(old.Source, c.Leaf, old.Problem))
}

func (m *Manager) buildStatus(src Source, leaf *x509.Certificate, problem string) *Status {
	s := &Status{
		Source:      src,
		DNSNames:    append([]string(nil), leaf.DNSNames...),
		Issuer:      issuerName(leaf),
		NotBefore:   leaf.NotBefore,
		NotAfter:    leaf.NotAfter,
		Fingerprint: Fingerprint(leaf.Raw),
		Problem:     problem,
	}
	for _, ip := range leaf.IPAddresses {
		s.IPs = append(s.IPs, ip.String())
	}
	if pemBytes, ok := m.CACertPEM(); ok {
		if ca, err := parseCertPEM(pemBytes); err == nil {
			s.CAFingerprint = Fingerprint(ca.Raw)
		}
	}
	if !m.envMode() {
		s.ExtraNames = m.ExtraNames()
		_, err := os.Stat(m.path(fileOrgCSRKey))
		s.PendingCSR = err == nil
	}
	if leaf.NotAfter.Sub(leaf.NotBefore) > appleMaxLeaf {
		s.Warning = "This certificate is valid for more than 825 days, which Apple devices refuse. Ask for one valid for 825 days or less."
	}
	return s
}

// Fingerprint is the SHA-256 of a DER certificate as colon-separated hex,
// the form Keychain Access and Windows show.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	var b strings.Builder
	for i, x := range sum {
		if i > 0 {
			b.WriteByte(':')
		}
		fmt.Fprintf(&b, "%02X", x)
	}
	return b.String()
}

func issuerName(c *x509.Certificate) string {
	if c.Issuer.CommonName != "" {
		return c.Issuer.CommonName
	}
	if len(c.Issuer.Organization) > 0 {
		return c.Issuer.Organization[0]
	}
	return c.Issuer.String()
}

func splitNames(v string) []string {
	var out []string
	for _, n := range strings.Split(v, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// writeFileAtomic replaces path with data, so a crash never leaves half a key.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// sameNames reports whether a certificate covers exactly want.
func sameNames(c *x509.Certificate, want Names) bool {
	return bytes.Equal([]byte(nameKey(c.DNSNames, c.IPAddresses)), []byte(nameKey(want.DNS, want.IPs)))
}

func nameKey(dns []string, ips []net.IP) string {
	all := make([]string, 0, len(dns)+len(ips))
	for _, d := range dns {
		all = append(all, "d:"+strings.ToLower(d))
	}
	for _, ip := range ips {
		all = append(all, "i:"+ip.String())
	}
	sort.Strings(all)
	return strings.Join(all, "|")
}

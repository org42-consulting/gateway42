package boxtls

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"sort"
	"strings"
)

// What the box CA may sign for. The CA carries these as X.509 name
// constraints, so a customer who trusts it trusts it for the box's own
// local names and private addresses only: even a stolen CA key cannot
// produce a certificate for a bank or a mail server that their devices
// accept. Customers with their own domain names use an organisation
// certificate instead.
var permittedSuffixes = []string{"local", "localhost", "lan", "internal", "home.arpa"}

var permittedRanges = mustCIDRs(
	"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", // RFC 1918
	"100.64.0.0/10", // carrier-grade NAT, also VPN overlays
	"127.0.0.0/8", "::1/128",
	"fc00::/7", // IPv6 unique local
)

func mustCIDRs(cidrs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

// PermittedName reports whether the box CA may sign for a DNS name.
func PermittedName(name string) bool {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	for _, s := range permittedSuffixes {
		if name == s || strings.HasSuffix(name, "."+s) {
			return true
		}
	}
	return false
}

// PermittedIP reports whether the box CA may sign for an address.
func PermittedIP(ip net.IP) bool {
	for _, n := range permittedRanges {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func permittedSuffixList() []string {
	out := make([]string, len(permittedSuffixes))
	for i, s := range permittedSuffixes {
		out[i] = "." + s
	}
	return out
}

// DiscoverNames lists what the box answers to: localhost, its mDNS name, and
// its loopback and private interface addresses.
func DiscoverNames() Names {
	n := Names{DNS: []string{"localhost"}, IPs: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}}
	if h, err := os.Hostname(); err == nil && h != "" {
		h = strings.ToLower(h)
		if !strings.Contains(h, ".") {
			h += ".local" // Linux reports the bare name; mDNS answers to name.local
		}
		if PermittedName(h) {
			n.DNS = append(n.DNS, h)
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return n
	}
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.IsLinkLocalUnicast() || !PermittedIP(ipn.IP) {
				continue
			}
			n.IPs = append(n.IPs, ipn.IP)
		}
	}
	return n
}

// wantNames is what the box certificate should cover now: the discovered
// names plus the admin's extras, deduplicated and in a stable order.
func (m *Manager) wantNames() Names {
	d := m.opts.Discover()
	dns := []string{}
	for _, n := range append(d.DNS, m.ExtraNames()...) {
		n = strings.ToLower(n)
		if PermittedName(n) && !contains(dns, n) {
			dns = append(dns, n)
		}
	}
	seen := map[string]bool{}
	ips := []net.IP{}
	for _, ip := range d.IPs {
		if PermittedIP(ip) && !seen[ip.String()] {
			seen[ip.String()] = true
			ips = append(ips, ip)
		}
	}
	sort.Strings(dns[1:]) // keep the first (localhost) first, sort the rest
	sort.Slice(ips, func(i, j int) bool { return ips[i].String() < ips[j].String() })
	return Names{DNS: dns, IPs: ips}
}

type caPair struct {
	cert *x509.Certificate
	key  crypto.Signer
}

// ensureCA loads the box CA, creating it on first use.
func (m *Manager) ensureCA() (caPair, error) {
	certPEM, errC := os.ReadFile(m.path(fileCACert))
	keyPEM, errK := os.ReadFile(m.path(fileCAKey))
	if errC == nil && errK == nil {
		cert, err := parseCertPEM(certPEM)
		if err != nil {
			return caPair{}, err
		}
		key, err := parseKeyPEM(keyPEM)
		if err != nil {
			return caPair{}, err
		}
		if !publicKeysEqual(cert.PublicKey, key.Public()) {
			return caPair{}, errors.New("box CA key does not match its certificate")
		}
		return caPair{cert, key}, nil
	}
	if !errors.Is(errC, os.ErrNotExist) && errC != nil {
		return caPair{}, errC
	}
	if !errors.Is(errK, os.ErrNotExist) && errK != nil {
		return caPair{}, errK
	}
	return m.createCA()
}

func (m *Manager) createCA() (caPair, error) {
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return caPair{}, err
	}
	now := m.opts.Now()
	host, _ := os.Hostname()
	if host == "" {
		host = "box"
	}
	tmpl := &x509.Certificate{
		SerialNumber: randomSerial(),
		Subject: pkix.Name{
			CommonName:   "Gateway42 box CA (" + host + ")",
			Organization: []string{"Gateway42"},
		},
		NotBefore:             now.Add(-time1h),
		NotAfter:              now.Add(caValidity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		// Server authentication only: clients check extended key usage up
		// the chain, so nothing this CA signs is trusted for email, code
		// signing or client certificates.
		ExtKeyUsage:                 []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         permittedSuffixes,
		PermittedIPRanges:           permittedRanges,
		// Name constraints only bind the name types they list. Listing an
		// impossible domain for email and URI names means no certificate
		// with such a name verifies under this CA.
		PermittedEmailAddresses: []string{"invalid"},
		PermittedURIDomains:     []string{"invalid"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return caPair{}, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return caPair{}, err
	}
	keyPEM, err := marshalKeyPEM(key)
	if err != nil {
		return caPair{}, err
	}
	// Key first: a certificate without its key would be reloaded as a
	// broken CA, a key without its certificate is simply recreated.
	if err := writeFileAtomic(m.path(fileCAKey), keyPEM, 0o600); err != nil {
		return caPair{}, err
	}
	if err := writeFileAtomic(m.path(fileCACert), pemCert(der), 0o644); err != nil {
		return caPair{}, err
	}
	// A new CA invalidates the leaf it did not sign.
	_ = os.Remove(m.path(fileBoxCert))
	_ = os.Remove(m.path(fileBoxKey))
	return caPair{cert, key}, nil
}

// ensureLeaf returns the box certificate, issuing a new one when there is
// none, it was signed by another CA, it expires within renewBefore, or the
// box's names or addresses changed.
func (m *Manager) ensureLeaf(ca caPair) (tls.Certificate, *x509.Certificate, error) {
	want := m.wantNames()
	if c, leaf, err := loadPairFiles(m.path(fileBoxCert), m.path(fileBoxKey)); err == nil {
		fresh := m.opts.Now().Add(renewBefore).Before(leaf.NotAfter)
		if leaf.CheckSignatureFrom(ca.cert) == nil && fresh && sameNames(leaf, want) {
			// box-cert.pem on disk is the leaf alone; the wire gets
			// leaf + CA so a client that lacks the CA still sees its
			// issuer.
			c.Certificate = append(c.Certificate, ca.cert.Raw)
			return c, leaf, nil
		}
	}
	return m.issueLeaf(ca, want)
}

func (m *Manager) issueLeaf(ca caPair, want Names) (tls.Certificate, *x509.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	now := m.opts.Now()
	notAfter := now.Add(leafValidity)
	if notAfter.After(ca.cert.NotAfter) {
		notAfter = ca.cert.NotAfter
	}
	cn := "Gateway42"
	if len(want.DNS) > 1 {
		cn = want.DNS[1] // the first after localhost: the box's own name
	}
	tmpl := &x509.Certificate{
		SerialNumber: randomSerial(),
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"Gateway42"}},
		NotBefore:    now.Add(-time1h),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     want.DNS,
		IPAddresses:  want.IPs,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	keyPEM, err := marshalKeyPEM(key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certPEM := pemCert(der)
	if err := writeFileAtomic(m.path(fileBoxKey), keyPEM, 0o600); err != nil {
		return tls.Certificate{}, nil, err
	}
	if err := writeFileAtomic(m.path(fileBoxCert), certPEM, 0o644); err != nil {
		return tls.Certificate{}, nil, err
	}
	// Serve the chain leaf → CA: orderChain drops nothing now, and a client
	// that lacks the CA in its store still cannot build the chain from the
	// leaf alone.
	return loadPair(append(certPEM, pemCert(ca.cert.Raw)...), keyPEM)
}

func randomSerial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return n.Add(n, big.NewInt(1)) // never zero
}

func pemCert(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func marshalKeyPEM(key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

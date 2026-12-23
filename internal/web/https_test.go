package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"encoding/xml"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gateway42/internal/boxtls"
)

// withTLS switches HTTPS on for a test with a box CA in a temp directory,
// backed by the test database's settings.
func withTLS(t *testing.T) *boxtls.Manager {
	t.Helper()
	m := boxtls.New(boxtls.Options{
		Dir:      t.TempDir(),
		Settings: st,
		Discover: func() boxtls.Names {
			return boxtls.Names{DNS: []string{"localhost", "box1.local"},
				IPs: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.168.1.50")}}
		},
	})
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	prevMgr, prevOn := tlsMgr, cfg.TLSEnabled
	tlsMgr, cfg.TLSEnabled = m, true
	t.Cleanup(func() { tlsMgr, cfg.TLSEnabled = prevMgr, prevOn })
	return m
}

func throughPolicy(ws *Server, h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	ws.PlainHTTPPolicy(h).ServeHTTP(rec, r)
	return rec
}

func TestPlainHTTPPolicy(t *testing.T) {
	withTestDB(t)
	withTLS(t)
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	req := func(remote, path string, overTLS bool) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "http://box1.local:7000"+path, nil)
		r.RemoteAddr = remote
		if overTLS {
			r.TLS = &tls.ConnectionState{}
		}
		return r
	}

	// Default: plain HTTP from the network is served — the product promise.
	ws := testServer()
	if rec := throughPolicy(ws, ok, req("192.168.1.9:5000", "/v1/chat/completions", false)); rec.Code != http.StatusTeapot {
		t.Fatalf("default, plain HTTP from the LAN = %d, want served", rec.Code)
	}

	if err := st.SetSetting(settingLANHTTP, "off"); err != nil {
		t.Fatal(err)
	}
	ws = testServer()
	rec := throughPolicy(ws, ok, req("192.168.1.9:5000", "/v1/chat/completions?x=1", false))
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "https://box1.local:7000/v1/chat/completions?x=1" {
		t.Errorf("off, plain from LAN = %d %q, want 308 to the same URL over https", rec.Code, rec.Header().Get("Location"))
	}
	for _, c := range []struct {
		name, remote, path string
		tls                bool
	}{
		{"HTTPS from the LAN", "192.168.1.9:5000", "/admin/panel", true},
		{"plain from this machine", "127.0.0.1:5000", "/v1/models", false},
		{"plain from this machine, IPv6", "[::1]:5000", "/v1/models", false},
		{"trust page", "192.168.1.9:5000", "/trust", false},
		{"trust download", "192.168.1.9:5000", "/trust/gateway42.mobileconfig", false},
		{"trust page styles", "192.168.1.9:5000", "/static/gateway42.css", false},
	} {
		if rec := throughPolicy(ws, ok, req(c.remote, c.path, c.tls)); rec.Code != http.StatusTeapot {
			t.Errorf("off, %s = %d, want served", c.name, rec.Code)
		}
	}

	// A forged X-Forwarded-For does not make a LAN client "local".
	r := req("192.168.1.9:5000", "/v1/models", false)
	r.Header.Set("X-Forwarded-For", "127.0.0.1")
	if rec := throughPolicy(ws, ok, r); rec.Code != http.StatusPermanentRedirect {
		t.Errorf("forged XFF = %d, want 308", rec.Code)
	}
}

// One port serves both, so the session cookie's Secure flag must follow the
// request: Secure over plain HTTP would be dropped and the admin could
// never log in at http://.
func TestSessionCookieSecureFollowsRequest(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	withTLS(t)
	ws := testServer()

	for _, overTLS := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if overTLS {
			r.TLS = &tls.ConnectionState{}
		}
		rec := httptest.NewRecorder()
		sess := ws.getSession(r)
		sess.Values["x"] = 1
		if err := sess.Save(r, rec); err != nil {
			t.Fatal(err)
		}
		cookies := rec.Result().Cookies()
		if len(cookies) != 1 || cookies[0].Secure != overTLS {
			t.Errorf("over TLS=%v: cookie Secure=%v, want %v", overTLS, cookies[0].Secure, overTLS)
		}
	}
}

// A page opened over http:// builds http:// links even with TLS on.
func TestPublicSchemeFollowsTheConnection(t *testing.T) {
	withTestDB(t)
	withTLS(t)
	r := httptest.NewRequest(http.MethodGet, "http://box1.local:7000/", nil)
	if got := publicScheme(r, cfg); got != "http" {
		t.Errorf("plain request: %s", got)
	}
	r.TLS = &tls.ConnectionState{}
	if got := publicScheme(r, cfg); got != "https" {
		t.Errorf("TLS request: %s", got)
	}
}

func get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://192.168.1.50:7000"+path, nil))
	return rec
}

func TestTrustPageAndDownloads(t *testing.T) {
	withTestDB(t)
	m := withTLS(t)
	initTemplates()
	caPEM, _ := m.CACertPEM()
	block, _ := pem.Decode(caPEM)

	page := get(t, "/trust")
	if page.Code != http.StatusOK {
		t.Fatalf("/trust = %d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{m.Status().CAFingerprint, "/trust/gateway42.mobileconfig", "Certificate Trust Settings", "https://192.168.1.50:7000/"} {
		if !strings.Contains(body, want) {
			t.Errorf("trust page lacks %q", want)
		}
	}
	// It must work on a network without internet.
	for _, external := range []string{"cdn.tailwindcss.com", "fonts.googleapis.com"} {
		if strings.Contains(body, external) {
			t.Errorf("trust page loads %s, which an offline network cannot reach", external)
		}
	}

	if rec := get(t, "/trust/gateway42-ca.pem"); rec.Code != 200 || rec.Body.String() != string(caPEM) {
		t.Errorf("PEM download = %d", rec.Code)
	}
	der := get(t, "/trust/gateway42-ca.crt")
	if der.Header().Get("Content-Type") != "application/x-x509-ca-cert" {
		t.Errorf("DER content type = %q", der.Header().Get("Content-Type"))
	}
	if c, err := x509.ParseCertificate(der.Body.Bytes()); err != nil || !c.IsCA {
		t.Errorf("DER download is not the CA: %v", err)
	}

	prof := get(t, "/trust/gateway42.mobileconfig")
	if prof.Header().Get("Content-Type") != "application/x-apple-aspen-config" {
		t.Errorf("profile content type = %q", prof.Header().Get("Content-Type"))
	}
	// Well-formed XML holding the CA as a root payload.
	dec := xml.NewDecoder(strings.NewReader(prof.Body.String()))
	var data string
	inData := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("profile is not well-formed XML: %v", err)
		}
		switch v := tok.(type) {
		case xml.StartElement:
			inData = v.Name.Local == "data"
		case xml.CharData:
			if inData {
				data += string(v)
			}
		case xml.EndElement:
			inData = false
		}
	}
	got, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
	if err != nil || string(got) != string(block.Bytes) {
		t.Error("profile payload is not the box CA")
	}
	if !strings.Contains(prof.Body.String(), "com.apple.security.root") {
		t.Error("profile payload type is not a root certificate")
	}
	if again := get(t, "/trust/gateway42.mobileconfig"); again.Body.String() != prof.Body.String() {
		t.Error("profile differs between downloads; reinstalling would duplicate it")
	}
}

// With an organisation certificate, devices trust the organisation's CA:
// the box CA is not offered, and the page says IT handles it.
func TestTrustDownloadsHiddenWithOrgCertificate(t *testing.T) {
	withTestDB(t)
	m := withTLS(t)
	initTemplates()

	csrPEM, err := m.CreateCSR(boxtls.CSRRequest{Names: []string{"ai.corp.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.InstallOrg(signForTest(t, csrPEM), nil); err != nil {
		t.Fatal(err)
	}

	if body := get(t, "/trust").Body.String(); !strings.Contains(body, "Managed by your organisation") || strings.Contains(body, "Download profile") {
		t.Error("trust page still offers the box CA with an organisation certificate")
	}
	for _, p := range []string{"/trust/gateway42-ca.pem", "/trust/gateway42-ca.crt", "/trust/gateway42.mobileconfig"} {
		if rec := get(t, p); rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", p, rec.Code)
		}
	}
}

// signForTest plays the organisation's CA: a throwaway self-signed issuer
// that signs csrPEM for server authentication.
func signForTest(t *testing.T, csrPEM []byte) []byte {
	t.Helper()
	block, _ := pem.Decode(csrPEM)
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caT := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Corp CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, _ := x509.CreateCertificate(rand.Reader, caT, caT, &key.PublicKey, key)
	ca, _ := x509.ParseCertificate(caDER)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: csr.Subject,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(12 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: csr.DNSNames,
	}, ca, csr.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestSettingsPageShowsHTTPSCard(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	m := withTLS(t)
	initTemplates()
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, requestWithSession(t, http.MethodGet, "/admin/settings-page",
		map[interface{}]interface{}{"admin": true}))
	body := rec.Body.String()
	for _, want := range []string{`id="https"`, "Box certificate", m.Status().Fingerprint, `class="trust-qr"`, "/trust", "Allow plain HTTP from other devices", "Create signing request"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}
}

func postHTTPS(t *testing.T, path string, form url.Values, admin bool) *httptest.ResponseRecorder {
	t.Helper()
	sess := map[interface{}]interface{}{csrfSessionKey: testCSRF}
	if admin {
		sess["admin"] = true
	}
	seed := requestWithSession(t, http.MethodGet, "/", sess)
	form.Set("_csrf", testCSRF)
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range seed.Cookies() {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, r)
	return rec
}

func TestHTTPSActions(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	m := withTLS(t)
	initTemplates()

	// Not an admin: nothing changes.
	if rec := postHTTPS(t, "/admin/https/lan-http", url.Values{}, false); rec.Header().Get("Location") != "/" {
		t.Errorf("anonymous toggle: Location %q", rec.Header().Get("Location"))
	}
	if v, _, _ := st.Setting(settingLANHTTP); v == "off" {
		t.Fatal("an anonymous request turned plain HTTP off")
	}

	// Unchecked box = off, persisted.
	postHTTPS(t, "/admin/https/lan-http", url.Values{}, true)
	if v, _, _ := st.Setting(settingLANHTTP); v != "off" {
		t.Errorf("lan http setting = %q, want off", v)
	}
	postHTTPS(t, "/admin/https/lan-http", url.Values{"lan_http": {"on"}}, true)
	if v, _, _ := st.Setting(settingLANHTTP); v != "on" {
		t.Errorf("lan http setting = %q, want on", v)
	}

	// Signing request: created, downloadable, discardable.
	postHTTPS(t, "/admin/https/csr", url.Values{"names": {"ai.corp.example\n192.168.1.50"}, "organization": {"Corp"}}, true)
	if _, ok := m.PendingCSR(); !ok {
		t.Fatal("no pending signing request after the form")
	}
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, requestWithSession(t, http.MethodGet, "/admin/https/csr", map[interface{}]interface{}{"admin": true}))
	if !strings.Contains(rec.Body.String(), "BEGIN CERTIFICATE REQUEST") {
		t.Errorf("CSR download = %d %.80s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/https/csr", nil))
	if strings.Contains(rec.Body.String(), "BEGIN CERTIFICATE REQUEST") {
		t.Error("the signing request was served to an anonymous visitor")
	}
	postHTTPS(t, "/admin/https/csr/cancel", url.Values{}, true)
	if _, ok := m.PendingCSR(); ok {
		t.Error("request not discarded")
	}

	// Extra names: a public name is refused, a .lan name lands in the cert.
	postHTTPS(t, "/admin/https/names", url.Values{"names": {"ai.example.com"}}, true)
	if len(m.ExtraNames()) != 0 {
		t.Error("public name accepted")
	}
	postHTTPS(t, "/admin/https/names", url.Values{"names": {"ai-box.lan"}}, true)
	if names := m.Status().DNSNames; !strings.Contains(strings.Join(names, ","), "ai-box.lan") {
		t.Errorf("certificate names = %v", names)
	}

	// Installing garbage leaves the box certificate live.
	before := m.Status().Fingerprint
	postHTTPS(t, "/admin/https/install", url.Values{"certificate": {"not a certificate"}}, true)
	if m.Status().Fingerprint != before || m.Status().Source != boxtls.SourceBox {
		t.Error("a bad upload changed the live certificate")
	}
}

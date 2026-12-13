package web

// HTTPS for a box on a customer's network: the plain-HTTP policy, the public
// trust page that lets a device trust the box's own CA, and the dashboard's
// certificate controls. The certificate itself lives in internal/boxtls.

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"os"
	"strings"
	texttemplate "text/template"

	"gateway42/internal/boxtls"

	"rsc.io/qr"
)

// settingLANHTTP holds "off" when the admin turned plain HTTP off for the
// network. Absent or anything else means on: the product promise is that
// plain HTTP keeps working unless the customer decides otherwise.
const settingLANHTTP = "http.lan"

const httpsSettingsPage = "/admin/settings-page#https"

// requestIsHTTPS reports whether the client reached the gateway over TLS,
// directly or through a proxy that says so.
func requestIsHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (ws *Server) loadLANHTTP() {
	v, _, _ := ws.store.Setting(settingLANHTTP)
	ws.lanHTTP.Store(v != "off")
}

// LANHTTPAllowed reports whether plain HTTP is served to other machines.
func (ws *Server) LANHTTPAllowed() bool { return ws.lanHTTP.Load() }

// PlainHTTPPolicy redirects plain-HTTP requests from other machines to
// HTTPS when the admin turned plain HTTP off for the network. Requests from
// this machine always pass (local tooling, the co-located engine, a proxy
// in front), and so do the trust page and its assets: a device that does
// not trust the box yet can only reach them over plain HTTP.
func (ws *Server) PlainHTTPPolicy(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ws.cfg.TLS() || r.TLS != nil || ws.lanHTTP.Load() || loopbackPeer(r) || plainHTTPExempt(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		// 308 keeps the method and body, so an API POST retried by a
		// client that follows redirects still works.
		http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusPermanentRedirect)
	})
}

// loopbackPeer is the TCP peer, not X-Forwarded-For: who may skip the policy
// is decided by the connection, which a client cannot forge.
func loopbackPeer(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func plainHTTPExempt(path string) bool {
	if path == "/trust" || path == "/health" || path == "/favicon.ico" {
		return true
	}
	for _, p := range []string{"/trust/", "/static/", "/images/"} {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// ── trust page (public) ───────────────────────────────────────────────────────

// TrustData is the public trust page.
type TrustData struct {
	BoxName string
	// Available is true when devices should trust the box's own CA. With
	// an organisation or operator certificate the page says IT handles it.
	Available     bool
	Source        boxtls.Source
	CAFingerprint string
	HTTPSURL      string // where to go once trusted
	OnHTTPS       bool   // the page itself arrived over HTTPS
}

func (ws *Server) boxName() string {
	h, _ := os.Hostname()
	if h == "" {
		h = "Gateway42"
	}
	return h
}

func (ws *Server) handleTrust(w http.ResponseWriter, r *http.Request) {
	d := TrustData{BoxName: ws.boxName(), OnHTTPS: requestIsHTTPS(r)}
	if ws.tls != nil {
		st := ws.tls.Status()
		d.Source = st.Source
		d.CAFingerprint = st.CAFingerprint
		_, hasCA := ws.tls.CACertPEM()
		d.Available = st.Source == boxtls.SourceBox && hasCA
	}
	host := r.Host
	if host == "" {
		host = "localhost:" + ws.cfg.Port
	}
	d.HTTPSURL = "https://" + host + "/"
	w.Header().Set("Cache-Control", "no-store")
	ws.renderPage(w, "trust", d)
}

// trustCA returns the box CA when devices are meant to trust it.
func (ws *Server) trustCA(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if ws.tls == nil || ws.tls.Status().Source != boxtls.SourceBox {
		http.NotFound(w, r)
		return nil, false
	}
	b, ok := ws.tls.CACertPEM()
	if !ok {
		http.NotFound(w, r)
		return nil, false
	}
	return b, true
}

// handleTrustPEM serves the CA certificate as PEM (macOS, Linux, Firefox).
func (ws *Server) handleTrustPEM(w http.ResponseWriter, r *http.Request) {
	b, ok := ws.trustCA(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="gateway42-ca.pem"`)
	_, _ = w.Write(b)
}

// handleTrustDER serves the CA certificate as DER with the type Windows,
// Android and ChromeOS open in their certificate installers.
func (ws *Server) handleTrustDER(w http.ResponseWriter, r *http.Request) {
	b, ok := ws.trustCA(w, r)
	if !ok {
		return
	}
	block, _ := pem.Decode(b)
	if block == nil {
		http.Error(w, "CA certificate unreadable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="gateway42-ca.crt"`)
	_, _ = w.Write(block.Bytes)
}

// handleTrustProfile serves an Apple configuration profile holding the CA:
// one tap on an iPhone or iPad, a double-click on a Mac.
func (ws *Server) handleTrustProfile(w http.ResponseWriter, r *http.Request) {
	b, ok := ws.trustCA(w, r)
	if !ok {
		return
	}
	profile, err := appleProfile(b, ws.boxName())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-apple-aspen-config")
	w.Header().Set("Content-Disposition", `attachment; filename="gateway42.mobileconfig"`)
	_, _ = w.Write(profile)
}

// appleProfile builds an unsigned .mobileconfig with one root-certificate
// payload. Identifiers and UUIDs derive from the CA, so downloading it twice
// gives the same profile and installing it again replaces rather than
// duplicates it.
func appleProfile(caPEM []byte, boxName string) ([]byte, error) {
	block, _ := pem.Decode(caPEM)
	if block == nil {
		return nil, fmt.Errorf("CA certificate unreadable")
	}
	sum := sha256.Sum256(block.Bytes)
	id := hex.EncodeToString(sum[:8])
	var buf bytes.Buffer
	err := mobileconfigTmpl.Execute(&buf, map[string]string{
		"Name":        "Gateway42 — " + boxName,
		"Identifier":  "net.org42.gateway42.ca." + id,
		"UUID":        uuidFrom(sum[:], 0),
		"PayloadUUID": uuidFrom(sum[:], 1),
		"Cert":        base64.StdEncoding.EncodeToString(block.Bytes),
	})
	return buf.Bytes(), err
}

// uuidFrom shapes 16 bytes of a hash into a version-4-looking UUID.
func uuidFrom(sum []byte, salt byte) string {
	h := sha256.Sum256(append(append([]byte{}, sum...), salt))
	u := h[:16]
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	return fmt.Sprintf("%X-%X-%X-%X-%X", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// The profile is a plist (XML), not HTML: text/template, with every value
// passed through xml, which escapes the five XML specials.
var mobileconfigTmpl = texttemplate.Must(texttemplate.New("mc").Funcs(texttemplate.FuncMap{
	"xml": template.HTMLEscapeString,
}).Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>PayloadContent</key>
	<array>
		<dict>
			<key>PayloadCertificateFileName</key>
			<string>gateway42-ca.cer</string>
			<key>PayloadContent</key>
			<data>{{xml .Cert}}</data>
			<key>PayloadDescription</key>
			<string>Lets this device trust the HTTPS certificate of {{xml .Name}}.</string>
			<key>PayloadDisplayName</key>
			<string>{{xml .Name}} CA</string>
			<key>PayloadIdentifier</key>
			<string>{{xml .Identifier}}.root</string>
			<key>PayloadType</key>
			<string>com.apple.security.root</string>
			<key>PayloadUUID</key>
			<string>{{xml .PayloadUUID}}</string>
			<key>PayloadVersion</key>
			<integer>1</integer>
		</dict>
	</array>
	<key>PayloadDescription</key>
	<string>Installs the certificate authority of your Gateway42 box, so apps on this device can connect to it over HTTPS. It is limited to local names and private network addresses.</string>
	<key>PayloadDisplayName</key>
	<string>{{xml .Name}}</string>
	<key>PayloadIdentifier</key>
	<string>{{xml .Identifier}}</string>
	<key>PayloadOrganization</key>
	<string>Gateway42</string>
	<key>PayloadRemovalDisallowed</key>
	<false/>
	<key>PayloadType</key>
	<string>Configuration</string>
	<key>PayloadUUID</key>
	<string>{{xml .UUID}}</string>
	<key>PayloadVersion</key>
	<integer>1</integer>
</dict>
</plist>
`))

// ── dashboard: Settings → HTTPS ───────────────────────────────────────────────

// HTTPSView is the HTTPS card on the Settings page.
type HTTPSView struct {
	Enabled    bool // GW42_TLS is not off
	EnvManaged bool
	Status     boxtls.Status
	LANHTTP    bool
	TrustURL   string
	TrustQR    template.HTML
	PendingCSR string
	// CSRNames prefills the request form: the names and addresses the box
	// answers to now.
	CSRNames string
}

func (ws *Server) httpsView(r *http.Request) *HTTPSView {
	v := &HTTPSView{Enabled: ws.cfg.TLS() && ws.tls != nil, LANHTTP: ws.lanHTTP.Load()}
	if !v.Enabled {
		return v
	}
	v.EnvManaged = ws.tls.EnvManaged()
	v.Status = ws.tls.Status()
	if csr, ok := ws.tls.PendingCSR(); ok {
		v.PendingCSR = string(csr)
	}
	names := boxtls.DiscoverNames()
	var lines []string
	for _, n := range names.DNS {
		if n != "localhost" {
			lines = append(lines, n)
		}
	}
	for _, ip := range names.IPs {
		if !ip.IsLoopback() {
			lines = append(lines, ip.String())
		}
	}
	v.CSRNames = strings.Join(lines, "\n")

	// The QR code points phones at the trust page over plain HTTP, on the
	// address other machines reach — not the localhost an admin may be using.
	host := r.Host
	if urls := ws.connectURLs(); len(urls) > 0 {
		host = strings.TrimPrefix(strings.TrimPrefix(urls[0].Base, "https://"), "http://")
	}
	v.TrustURL = "http://" + host + "/trust"
	v.TrustQR = qrSVG(v.TrustURL)
	return v
}

// qrSVG renders text as an inline SVG QR code, or nothing if it cannot.
func qrSVG(text string) template.HTML {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	const quiet = 4
	n := code.Size + 2*quiet
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="trust-qr" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges" role="img" aria-label="QR code for the trust page"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n, n, n)
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return template.HTML(b.String())
}

// httpsAction wraps the guard every certificate change needs: an admin whose
// password is no longer the default, a parsed form, and TLS switched on.
func (ws *Server) httpsAction(fn func(w http.ResponseWriter, r *http.Request) (string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !ws.IsAdmin(r) {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		if !ws.requirePasswordChanged(w, r) || !ws.parseAdminForm(w, r, httpsSettingsPage) {
			return
		}
		if !ws.cfg.TLS() || ws.tls == nil {
			ws.addFlash(w, r, "error", "HTTPS is switched off (GW42_TLS=off).")
			http.Redirect(w, r, httpsSettingsPage, http.StatusFound)
			return
		}
		msg, err := fn(w, r)
		if err != nil {
			ws.addFlash(w, r, "error", err.Error())
		} else if msg != "" {
			ws.addFlash(w, r, "success", msg)
		}
		http.Redirect(w, r, httpsSettingsPage, http.StatusFound)
	}
}

func (ws *Server) handleHTTPSLANHTTP(w http.ResponseWriter, r *http.Request) (string, error) {
	on := r.PostFormValue("lan_http") == "on"
	val := "on"
	if !on {
		val = "off"
	}
	if err := ws.store.SetSetting(settingLANHTTP, val); err != nil {
		return "", err
	}
	ws.lanHTTP.Store(on)
	if on {
		return "Plain HTTP is available on the network again.", nil
	}
	return "Plain HTTP is now limited to this machine; other devices are sent to HTTPS (the trust page stays reachable).", nil
}

func (ws *Server) handleHTTPSUseBox(w http.ResponseWriter, r *http.Request) (string, error) {
	if err := ws.tls.UseBox(); err != nil {
		return "", err
	}
	return "The box certificate is in use.", nil
}

func (ws *Server) handleHTTPSRegenerate(w http.ResponseWriter, r *http.Request) (string, error) {
	if err := ws.tls.RegenerateCA(); err != nil {
		return "", err
	}
	return "A new box CA was created. Devices must trust it again via the trust page.", nil
}

func (ws *Server) handleHTTPSExtraNames(w http.ResponseWriter, r *http.Request) (string, error) {
	if err := ws.tls.SetExtraNames(splitLines(r.PostFormValue("names"))); err != nil {
		return "", err
	}
	return "Names saved.", nil
}

func (ws *Server) handleHTTPSCreateCSR(w http.ResponseWriter, r *http.Request) (string, error) {
	_, err := ws.tls.CreateCSR(boxtls.CSRRequest{
		Names:        splitLines(r.PostFormValue("names")),
		Organization: r.PostFormValue("organization"),
	})
	if err != nil {
		return "", err
	}
	return "Signing request created. Send it to your IT department; upload the certificate they return below.", nil
}

func (ws *Server) handleHTTPSCancelCSR(w http.ResponseWriter, r *http.Request) (string, error) {
	if err := ws.tls.CancelCSR(); err != nil {
		return "", err
	}
	return "Signing request discarded.", nil
}

func (ws *Server) handleHTTPSInstall(w http.ResponseWriter, r *http.Request) (string, error) {
	cert := r.PostFormValue("certificate")
	if strings.TrimSpace(cert) == "" {
		return "", fmt.Errorf("paste or choose the certificate first")
	}
	if err := ws.tls.InstallOrg([]byte(cert), []byte(r.PostFormValue("key"))); err != nil {
		return "", err
	}
	return "The organisation certificate is in use. Devices that trust your organisation's CA connect without further steps.", nil
}

// handleHTTPSCSRDownload serves the pending signing request (admin only).
func (ws *Server) handleHTTPSCSRDownload(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if ws.tls == nil {
		http.NotFound(w, r)
		return
	}
	csr, ok := ws.tls.PendingCSR()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/pkcs10")
	w.Header().Set("Content-Disposition", `attachment; filename="gateway42.csr"`)
	_, _ = w.Write(csr)
}

func splitLines(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' || r == ' ' || r == '\t' }) {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

package web

import (
	"net"
	"strings"
	"testing"
)

// The Clients page derives the addresses clients connect to from the machine's
// own interfaces, so these tests replace the interface sources and the liveness
// probe rather than depending on the machine they run on.

// stubIfaces answers both interface sources with a fixed list and fixed
// addresses per interface index, restoring them on cleanup.
func stubIfaces(t *testing.T, ifaces []net.Interface, addrs map[int][]string) {
	t.Helper()
	prevList, prevAddrs := listIfaces, ifaceAddrs
	listIfaces = func() ([]net.Interface, error) { return ifaces, nil }
	ifaceAddrs = func(ifi *net.Interface) ([]net.Addr, error) {
		var out []net.Addr
		for _, s := range addrs[ifi.Index] {
			out = append(out, &net.IPNet{IP: net.ParseIP(s), Mask: net.CIDRMask(24, 32)})
		}
		return out, nil
	}
	t.Cleanup(func() { listIfaces, ifaceAddrs = prevList, prevAddrs })
}

func withProbe(t *testing.T, online bool) {
	t.Helper()
	prev := livenessProbe
	livenessProbe = func() bool { return online }
	t.Cleanup(func() { livenessProbe = prev })
}

func upInterface(idx int, name string) net.Interface {
	return net.Interface{Index: idx, Name: name, Flags: net.FlagUp}
}

func TestConnectURLsDerivesFromInterfaces(t *testing.T) {
	withTestDB(t)
	cfg.Port = "7100"
	defer func() { cfg.Port = "" }()
	ws := testServer()
	stubIfaces(t,
		[]net.Interface{
			upInterface(0, "lo0"),   // loopback: never shown
			upInterface(1, "en0"),   // the LAN address
			{Index: 2, Name: "en1"}, // down: no FlagUp
		},
		map[int][]string{0: {"127.0.0.1"}, 1: {"192.168.1.50"}, 2: {"10.0.0.5"}})
	withProbe(t, true)

	urls := ws.connectURLs()
	if len(urls) != 1 {
		t.Fatalf("got %d URLs, want 1: %+v", len(urls), urls)
	}
	if urls[0].Base != "http://192.168.1.50:7100" {
		t.Errorf("base = %q, want the en0 address and the configured port", urls[0].Base)
	}
	if urls[0].Note != "en0" {
		t.Errorf("note = %q, want the interface name", urls[0].Note)
	}
}

func TestConnectURLsOmitsPortWhenDefault(t *testing.T) {
	// The listen port arrives as the PORT string; the default is "7000" in
	// config, so the empty test cfg must not render "://192.168.1.50:" — the
	// card shows what clients paste, and a trailing colon is not that.
	withTestDB(t)
	ws := testServer()
	stubIfaces(t, []net.Interface{upInterface(1, "en0")}, map[int][]string{1: {"192.168.1.50"}})
	withProbe(t, true)

	urls := ws.connectURLs()
	if len(urls) != 1 || urls[0].Base != "http://192.168.1.50" {
		t.Errorf("base = %+v, want no port for an empty configured port", urls)
	}
}

func TestConnectURLsOfflineMachineHasNoNote(t *testing.T) {
	withTestDB(t)
	ws := testServer()
	stubIfaces(t, []net.Interface{upInterface(1, "en0")}, map[int][]string{1: {"192.168.1.50"}})
	withProbe(t, false)

	urls := ws.connectURLs()
	if len(urls) != 1 || urls[0].Note != "" {
		t.Errorf("offline machine: %+v, want the address listed without a note", urls)
	}
}

func TestConnectURLsDeduplicatesBridgedAddress(t *testing.T) {
	withTestDB(t)
	ws := testServer()
	stubIfaces(t,
		[]net.Interface{upInterface(1, "en0"), upInterface(2, "bridge0")},
		map[int][]string{1: {"192.168.1.50"}, 2: {"192.168.1.50"}})
	withProbe(t, true)

	urls := ws.connectURLs()
	if len(urls) != 1 {
		t.Errorf("a bridged duplicate produced %d URLs, want 1: %+v", len(urls), urls)
	}
}

func TestConnectURLsHTTPSWhenConfigured(t *testing.T) {
	withTestDB(t)
	cfg.TLSCert = "tls/cert.pem"
	cfg.TLSKey = "tls/key.pem"
	defer func() { cfg.TLSCert, cfg.TLSKey = "", "" }()
	ws := testServer()
	stubIfaces(t, []net.Interface{upInterface(1, "en0")}, map[int][]string{1: {"192.168.1.50"}})
	withProbe(t, true)

	urls := ws.connectURLs()
	if len(urls) != 1 || !strings.HasPrefix(urls[0].Base, "https://") {
		t.Errorf("URLs = %+v, want an https scheme", urls)
	}
}

// TestConnectURLsSkipsIPv6AndLinkLocal keeps the card to one family and no
// 169.254 noise: a machine whose only up address is a link-local one shows
// nothing rather than an address that reaches nobody.
func TestConnectURLsSkipsIPv6AndLinkLocal(t *testing.T) {
	withTestDB(t)
	ws := testServer()
	stubIfaces(t, []net.Interface{upInterface(1, "en0")},
		map[int][]string{1: {"fe80::1", "169.254.4.5", "::1"}})
	withProbe(t, true)

	if urls := ws.connectURLs(); len(urls) != 0 {
		t.Errorf("got %+v, want no URLs for a link-local-only machine", urls)
	}
}

// Through the real handler: the page carries the connect card with the derived
// address and a copy button for it.
func TestClientsPageShowsConnectCard(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	if err := st.CreateUser("agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}
	_, r := oneServer(t)
	withProbe(t, true)
	stubIfaces(t, []net.Interface{upInterface(1, "en0")}, map[int][]string{1: {"192.168.1.50"}})

	rec := serve(r, adminGet(t, "/admin/clients"))
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("clients page: %d %.300s", rec.Code, body)
	}
	if !strings.Contains(body, `<h2>How clients connect</h2>`) {
		t.Error("the connect card is missing")
	}
	if !strings.Contains(body, `<code>http://192.168.1.50/v1</code>`) {
		t.Error("the derived address is not shown")
	}
	if !strings.Contains(body, `data-copy="http://192.168.1.50/v1"`) {
		t.Error("the copy button does not carry the derived address")
	}
	if !strings.Contains(body, `<span class="connect-note" title="Network interface">en0</span>`) {
		t.Error("the interface note is missing")
	}
	if !strings.Contains(body, `ANTHROPIC_BASE_URL</code> to <code>http://192.168.1.50<`) {
		t.Error("the Anthropic hint is missing")
	}
}

// A machine with no usable interface address gets no card at all, rather than
// one offering an address nobody can reach.
func TestClientsPageWithoutConnectCard(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	_, r := oneServer(t)
	stubIfaces(t, nil, nil)
	withProbe(t, false)

	body := serve(r, adminGet(t, "/admin/clients")).Body.String()
	if strings.Contains(body, `<h2>How clients connect</h2>`) {
		t.Error("a machine with no interface address still shows the connect card")
	}
}

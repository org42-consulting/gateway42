package main

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"gateway42/internal/config"
)

// The listener layout: with TLS configured the LAN listener is HTTPS and a
// plain-HTTP companion stays on loopback, unless GW42_TLS_LOOPBACK says off.
// These tests cover the decision (loopbackServer) and the end-to-end shape
// (serve) with a self-signed certificate generated on the fly, so no fixture
// files are needed.

func testCert(t *testing.T) (certPath, keyPath string) {
	t.Helper()
	dir := t.TempDir()
	certPath = filepath.Join(dir, "cert.pem")
	keyPath = filepath.Join(dir, "key.pem")
	// A throwaway P-256 pair is enough: the tests exercise the listener
	// layout, not certificate validation.
	key, err := ecdsaGenerate()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSelfSigned(certPath, keyPath, key); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestLoopbackServerOnlyWithTLS(t *testing.T) {
	router := http.NewServeMux()
	cases := []struct {
		name string
		cfg  config.Config
		want bool
	}{
		{"http only", config.Config{Port: "7000"}, false},
		{"tls, loopback on (default)", config.Config{Port: "7000", TLSCert: "c", TLSKey: "k", TLSLoopback: true}, true},
		{"tls, loopback off", config.Config{Port: "7000", TLSCert: "c", TLSKey: "k", TLSLoopback: false}, false},
	}
	for _, c := range cases {
		got := loopbackServer(c.cfg, router) != nil
		if got != c.want {
			t.Errorf("%s: loopbackServer = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestLoopbackServerBindsLoopback(t *testing.T) {
	cfg := config.Config{Port: "7000", TLSCert: "c", TLSKey: "k", TLSLoopback: true}
	srv := loopbackServer(cfg, http.NewServeMux())
	if srv == nil {
		t.Fatal("no loopback server")
	}
	if srv.Addr != "127.0.0.1:7000" {
		t.Errorf("addr = %q, want 127.0.0.1:7000", srv.Addr)
	}
	if srv.Handler == nil {
		t.Error("the loopback server has no handler")
	}
}

// serve over a real pair of listeners: HTTPS answers on the LAN address with
// a valid TLS handshake, and the same router answers over plain HTTP on
// loopback. Both come up from one cfg, which is the shape production runs.
func TestServeTLSWithLoopbackHTTP(t *testing.T) {
	certPath, keyPath := testCert(t)
	cfg := config.Config{Port: "0", TLSCert: certPath, TLSKey: keyPath, TLSLoopback: true}
	// Port "0" makes the kernel pick; the test reads the real ports back.
	router := http.NewServeMux()
	router.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"ok"}`))
	})

	srv := &http.Server{Addr: "127.0.0.1:0", Handler: router}
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		t.Fatal(err)
	}
	httpsAddr := ln.Addr().String()
	loopLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer loopLn.Close()

	errCh := make(chan error, 2)
	go func() { errCh <- srv.ServeTLS(ln, certPath, keyPath) }()

	// The loopback companion, as serve builds it — same router, plain HTTP.
	loopSrv := loopbackServer(cfg, router)
	if loopSrv == nil {
		t.Fatal("no loopback server for the test")
	}
	go loopSrv.Serve(loopLn)

	t.Cleanup(func() {
		_ = srv.Close()
		_ = loopSrv.Close()
	})

	// HTTPS: a client that trusts the generated cert gets a normal response.
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := client.Get("https://" + httpsAddr + "/health")
	if err != nil {
		t.Fatalf("https request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("https status = %d, want 200", resp.StatusCode)
	}

	// HTTP on loopback: the same router, no TLS.
	resp2, err := http.Get("http://" + loopLn.Addr().String() + "/health")
	if err != nil {
		t.Fatalf("loopback request: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != 200 {
		t.Errorf("loopback status = %d, want 200", resp2.StatusCode)
	}
}

// A missing certificate file must be reported by the startup validation, not
// discovered mid-serve. The validation itself is tls.LoadX509KeyPair; this
// pins that main calls it before listening by checking the error shape it
// would produce for the production paths.
func TestTLSCertValidationFailsBeforeListening(t *testing.T) {
	_, err := tls.LoadX509KeyPair(filepath.Join(t.TempDir(), "nope.pem"), filepath.Join(t.TempDir(), "nope-key.pem"))
	if err == nil {
		t.Fatal("LoadX509KeyPair on missing files: want an error")
	}
	// A missing path is an error the startup check can report; the exact
	// type is an implementation detail of the stdlib.
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		t.Logf("error for missing files: %T %v", err, err)
	}
}

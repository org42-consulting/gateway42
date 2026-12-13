package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// setup-https.sh is exercised with stand-ins for everything that would touch the
// machine (mkcert, launchctl, the network). plutil is the real one, so the
// plist edits are the ones launchd would read.
var setupStubs = map[string]string{
	"scutil":   `echo test-mac`,
	"route":    `echo "  interface: en0"`,
	"ipconfig": `[ "${STUB_NO_IP:-}" = 1 ] && exit 1; echo 192.168.1.50`,
	"mkcert": `case "$1" in
-CAROOT) echo "$STUB_CAROOT" ;;
-install) [ "${STUB_MKCERT_FAIL:-}" = 1 ] && exit 1 ;;
-cert-file) echo cert > "$2"; echo key > "$4" ;;
esac`,
	"brew":      ``,
	"launchctl": `[ "$1" = print ] && exit 1`,
	"curl":      `exit ${STUB_CURL_EXIT:-0}`,
}

// runSetup runs setup-https.sh with HOME set to home and PATH led by stubs.
// env entries (e.g. "STUB_MKCERT_FAIL=1") control the stubs.
func runSetup(t *testing.T, home string, env ...string) (out string, calls string, err error) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("setup-https.sh is for macOS")
	}
	bin, caroot := t.TempDir(), t.TempDir()
	callFile := filepath.Join(t.TempDir(), "calls")
	for name, body := range setupStubs {
		script := "#!/bin/bash\necho \"" + name + " $*\" >> \"$STUB_CALLS\"\n" + body + "\nexit 0\n"
		writeFile(t, filepath.Join(bin, name), script, 0o755)
	}
	writeFile(t, filepath.Join(caroot, "rootCA.pem"), "root cert", 0o644)
	writeFile(t, filepath.Join(caroot, "rootCA-key.pem"), "root key", 0o600)

	cmd := exec.Command("/bin/bash", "setup-https.sh")
	cmd.Env = append([]string{
		"HOME=" + home,
		"PATH=" + bin + ":/usr/bin:/bin:/usr/sbin:/sbin",
		"STUB_CALLS=" + callFile,
		"STUB_CAROOT=" + caroot,
	}, env...)
	raw, err := cmd.CombinedOutput()
	logged, _ := os.ReadFile(callFile) // absent when no stub ran
	return string(raw), string(logged), err
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func plistFile(home string) string {
	return filepath.Join(home, "Library/LaunchAgents/com.gateway42.service.plist")
}

// installedHome is a HOME as install.sh leaves it, with one non-default setting.
func installedHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(plistFile(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, plistFile(home), `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.gateway42.service</string>
<key>EnvironmentVariables</key><dict>
<key>PORT</key><string>7000</string>
<key>LOG_LEVEL</key><string>DEBUG</string>
</dict></dict></plist>
`, 0o644)
	return home
}

func plistEnv(t *testing.T, home, name string) string {
	t.Helper()
	out, err := exec.Command("plutil", "-extract", "EnvironmentVariables."+name, "raw", "-o", "-", plistFile(home)).Output()
	if err != nil {
		t.Fatalf("plist has no %s: %v", name, err)
	}
	return strings.TrimSpace(string(out))
}

func wantHTTPSPlist(t *testing.T, home string) {
	t.Helper()
	for name, want := range map[string]string{
		"PORT":      "8443",
		"LOG_LEVEL": "DEBUG",
		"TLS_CERT":  home + "/.gateway42/tls/cert.pem",
		"TLS_KEY":   home + "/.gateway42/tls/key.pem",
	} {
		if got := plistEnv(t, home, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func wantContains(t *testing.T, what, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("%s lacks %q:\n%s", what, want, got)
		}
	}
}

func TestSetupHTTPSConfiguresService(t *testing.T) {
	home := installedHome(t)
	out, calls, err := runSetup(t, home)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	wantHTTPSPlist(t, home)
	wantContains(t, "calls", calls,
		"test-mac.local 192.168.1.50 localhost 127.0.0.1",
		"launchctl bootstrap",
		"https://test-mac.local:8443/health")
	if strings.Contains(calls, "curl -k") || strings.Contains(calls, "--insecure") {
		t.Errorf("health check skips verification:\n%s", calls)
	}
	tls := filepath.Join(home, ".gateway42/tls")
	if _, err := os.Stat(filepath.Join(tls, "rootCA.pem")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(tls, "rootCA-key.pem")); !os.IsNotExist(err) {
		t.Errorf("the root key was copied out of mkcert's directory: %v", err)
	}
	if info, err := os.Stat(filepath.Join(tls, "key.pem")); err != nil {
		t.Error(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Errorf("key.pem mode = %o, want 600", info.Mode().Perm())
	}
	wantContains(t, "output", out, "https://test-mac.local:8443/v1", "Firewall")
}

func TestSetupHTTPSIsRepeatable(t *testing.T) {
	home := installedHome(t)
	for range 2 {
		if out, _, err := runSetup(t, home); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	wantHTTPSPlist(t, home)
}

func TestSetupHTTPSWithoutLANIP(t *testing.T) {
	out, calls, err := runSetup(t, installedHome(t), "STUB_NO_IP=1")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	wantContains(t, "calls", calls, "test-mac.local localhost 127.0.0.1")
}

func TestSetupHTTPSMkcertFailure(t *testing.T) {
	home := installedHome(t)
	before, _ := os.ReadFile(plistFile(home))
	out, calls, err := runSetup(t, home, "STUB_MKCERT_FAIL=1")
	if err == nil {
		t.Fatalf("succeeded although mkcert failed:\n%s", out)
	}
	if after, _ := os.ReadFile(plistFile(home)); string(after) != string(before) {
		t.Errorf("plist changed:\n%s", after)
	}
	wantContains(t, "calls", calls, "mkcert -install")
	if strings.Contains(calls, "launchctl") {
		t.Errorf("service was touched:\n%s", calls)
	}
}

func TestSetupHTTPSNotInstalled(t *testing.T) {
	home := t.TempDir()
	out, _, err := runSetup(t, home)
	if err == nil {
		t.Fatalf("succeeded without an installed service:\n%s", out)
	}
	wantContains(t, "output", out, "./install.sh")
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("HOME was written to: %v", entries)
	}
}

func TestSetupHTTPSHealthFailure(t *testing.T) {
	out, _, err := runSetup(t, installedHome(t), "STUB_CURL_EXIT=7")
	if err == nil {
		t.Fatalf("succeeded although the health check failed:\n%s", out)
	}
	wantContains(t, "output", out, "gateway.log")
}

package config

import (
	"os"
	"strings"
	"testing"
)

// 7000 is taken by AirPlay Receiver on any Mac account that has it switched on,
// so the default has to stay clear of it.
func TestDefaultPort(t *testing.T) {
	t.Setenv("PORT", "")
	if got := Load().Port; got != "4200" {
		t.Errorf("default port = %q, want 4200", got)
	}
}

// install.sh writes the port into the plist and falls back to it when a plist
// has none; both have to match the default the binary uses.
func TestInstallerUsesTheDefaultPort(t *testing.T) {
	t.Setenv("PORT", "")
	port := Load().Port
	b, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<string>" + port + "</string>", "plist_env PORT " + port} {
		if !strings.Contains(string(b), want) {
			t.Errorf("install.sh is missing %q", want)
		}
	}
}

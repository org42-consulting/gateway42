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

func TestMonitorSettings(t *testing.T) {
	t.Setenv("GW42_MONITOR_INTERVAL", "")
	t.Setenv("GW42_MONITOR_RETENTION_DAYS", "")
	if c := Load(); c.MonitorIntervalSec != 15 || c.MonitorRetentionDays != 7 {
		t.Errorf("defaults: interval %d, retention %d; want 15 and 7", c.MonitorIntervalSec, c.MonitorRetentionDays)
	}
	t.Setenv("GW42_MONITOR_INTERVAL", "2")
	if got := Load().MonitorIntervalSec; got != 5 {
		t.Errorf("GW42_MONITOR_INTERVAL=2 gives %d, want the minimum 5", got)
	}
	t.Setenv("GW42_MONITOR_INTERVAL", "30")
	t.Setenv("GW42_MONITOR_RETENTION_DAYS", "14")
	if c := Load(); c.MonitorIntervalSec != 30 || c.MonitorRetentionDays != 14 {
		t.Errorf("set: interval %d, retention %d; want 30 and 14", c.MonitorIntervalSec, c.MonitorRetentionDays)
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

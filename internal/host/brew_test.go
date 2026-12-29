package host

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const (
	brewBin   = "/opt/homebrew/bin/brew"
	brewList  = brewBin + " list --versions omlx"
	brewInfo  = brewBin + " info --json=v2 --formula omlx"
	brewFresh = brewBin + " update"
	brewOld   = brewBin + " outdated --json=v2 --formula omlx"
	brewUp    = "/usr/bin/env HOMEBREW_NO_INSTALL_CLEANUP=1 HOMEBREW_NO_AUTO_UPDATE=1 " + brewBin + " upgrade --yes --formula omlx"
)

// exitWith is a real exit error, as a tool that said no gives.
func exitWith(script string) error {
	_, err := exec.Command("sh", "-c", script).Output()
	return err
}

// brewMac has oMLX 0.8.7 from Homebrew, and no update. brew info must be
// asked with --formula: homebrew-cask has an omlx of its own, and a bare
// name reads the cask, which has none of the Cellar's versions.
func brewMac() *fakeRunner {
	return &fakeRunner{path: []string{brewBin}, fail: map[string]error{}, out: map[string]string{
		brewList: "omlx 0.8.7\n",
		brewInfo: `{"formulae":[{"linked_keg":"0.8.7","pinned":false,"disabled":false,"installed":[{"version":"0.8.7"}]}]}`,
		brewOld:  `{"formulae":[],"casks":[]}`,
	}}
}

// TestBrewInfoReadsTheFormula guards the --formula flags: a bare name hits
// the cask, whose JSON has empty formulae and no installed version.
func TestBrewInfoReadsTheFormula(t *testing.T) {
	const brew = "/opt/homebrew/bin/brew"
	f := &fakeRunner{path: []string{brew}, out: map[string]string{
		brewList: "omlx 0.8.7\n",
		brewInfo: `{"formulae":[],"casks":[{"token":"omlx","version":"0.8.9"}]}`,
	}}
	if _, err := BrewInfo(context.Background(), f, OMLXService); err == nil {
		t.Error("the cask's answer passed as the formula's")
	}
	if !slices.Contains(f.asked, brew+" info --json=v2 --formula omlx") {
		t.Errorf("asked %q, want it with --formula", f.asked)
	}
}

func TestBrewInfo(t *testing.T) {
	f := brewMac()
	got, err := BrewInfo(context.Background(), f, OMLXService)
	if err != nil || got != (BrewPackage{Installed: "0.8.7"}) {
		t.Errorf("got %+v, %v", got, err)
	}
	f.out[brewInfo] = `{"formulae":[{"linked_keg":null,"pinned":true,"disabled":true,"installed":[{"version":"0.8.7"}]}]}`
	got, err = BrewInfo(context.Background(), f, OMLXService)
	if err != nil || got != (BrewPackage{Installed: "0.8.7", Pinned: true, Disabled: true}) {
		t.Errorf("pinned, disabled and unlinked: got %+v, %v", got, err)
	}
}

func TestBrewInfoTwoVersions(t *testing.T) {
	f := brewMac()
	f.out[brewList] = "omlx 0.8.7 0.8.8\n"
	f.out[brewInfo] = `{"formulae":[{"linked_keg":"0.8.8","installed":[{"version":"0.8.8"},{"version":"0.8.7"}]}]}`
	if got, err := BrewInfo(context.Background(), f, OMLXService); err != nil || got.Installed != "0.8.8" {
		t.Errorf("got %+v, %v, want the linked 0.8.8", got, err)
	}
}

func TestBrewInfoNotBrew(t *testing.T) {
	notInstalled := brewMac()
	delete(notInstalled.out, brewList)
	notInstalled.fail[brewList] = exitWith("exit 1")
	for name, c := range map[string]struct {
		f    *fakeRunner
		spec ServiceSpec
	}{
		"no brew":       {&fakeRunner{}, OMLXService},
		"no formula":    {brewMac(), MfluxibleService},
		"not installed": {notInstalled, OMLXService},
	} {
		if _, err := BrewInfo(context.Background(), c.f, c.spec); !errors.Is(err, ErrNotBrew) {
			t.Errorf("%s: %v, want ErrNotBrew", name, err)
		}
	}
	notInstalled.fail[brewList] = exitWith("echo 'Error: broken tap' >&2; exit 1")
	if _, err := BrewInfo(context.Background(), notInstalled, OMLXService); err == nil || errors.Is(err, ErrNotBrew) {
		t.Errorf("brew's own error: %v, want one that is not ErrNotBrew", err)
	}
}

func TestCheckBrewUpdate(t *testing.T) {
	f := brewMac()
	got, err := CheckBrewUpdate(context.Background(), f, OMLXService)
	if err != nil || got != (BrewPackage{Installed: "0.8.7"}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if !slices.Equal(f.ran, []string{brewFresh}) {
		t.Errorf("ran %q", f.ran)
	}
	if want := []string{brewList, brewInfo, brewList, brewInfo, brewOld}; !slices.Equal(f.asked, want) {
		t.Errorf("asked %q, want %q", f.asked, want)
	}
}

// brew outdated <formula> exits 1 because there is an update.
func TestBrewOutdatedExitOne(t *testing.T) {
	f := brewMac()
	f.out[brewOld] = `{"formulae":[{"name":"omlx","installed_versions":["0.8.7"],"current_version":"0.8.8"}]}`
	f.fail[brewOld] = exitWith("exit 1")
	if got, err := CheckBrewUpdate(context.Background(), f, OMLXService); err != nil || got.Available != "0.8.8" {
		t.Errorf("got %+v, %v, want 0.8.8 available", got, err)
	}
	f.out[brewOld] = "oops"
	if _, err := CheckBrewUpdate(context.Background(), f, OMLXService); err == nil {
		t.Error("output that is not JSON must be an error")
	}
	f.out[brewOld] = ""
	f.fail[brewOld] = nil
	if _, err := CheckBrewUpdate(context.Background(), f, OMLXService); err == nil {
		t.Error("no output must be an error, not up to date")
	}
}

func TestCheckBrewUpdateOffline(t *testing.T) {
	f := brewMac()
	f.out[brewFresh] = "fatal: unable to access 'https://github.com/jundot/omlx/'\n"
	f.fail[brewFresh] = exitWith("exit 1")
	_, err := CheckBrewUpdate(context.Background(), f, OMLXService)
	if err == nil || !strings.Contains(err.Error(), "unable to access") {
		t.Errorf("err %v, want what brew said", err)
	}
	if slices.Contains(f.asked, brewOld) {
		t.Error("asked the old lists for updates after the refresh failed")
	}
}

func TestBrewUpgrade(t *testing.T) {
	f := brewMac()
	if err := BrewUpgrade(context.Background(), f, OMLXService); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.ran, []string{brewUp}) {
		t.Errorf("ran %q", f.ran)
	}
	var out strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&out, "line %d.\n", i)
	}
	f.out[brewUp], f.fail[brewUp] = out.String(), exitWith("exit 1")
	err := BrewUpgrade(context.Background(), f, OMLXService)
	if err == nil || !strings.Contains(err.Error(), "line 81.") || !strings.Contains(err.Error(), "line 100.") ||
		strings.Contains(err.Error(), "line 80.") || strings.Contains(err.Error(), "line 1.") {
		t.Errorf("err %v, want the last 20 lines", err)
	}
}

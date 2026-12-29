package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// An engine's version and updates, as Homebrew knows them. The service
// commands are in service.go.

// ErrNotBrew means that Homebrew did not install the engine on this Mac.
var ErrNotBrew = errors.New("not installed with Homebrew")

const (
	// brewRefreshTimeout bounds `brew update`, which fetches every tap.
	brewRefreshTimeout = 5 * time.Minute
	// brewUpgradeTimeout bounds `brew upgrade`: oMLX is built from source.
	brewUpgradeTimeout = 2 * time.Hour
	// brewTailLines is how much of a failed command's output its error quotes.
	brewTailLines = 20
)

// BrewPackage is an engine's formula as Homebrew reports it.
type BrewPackage struct {
	Installed string // the linked version, else the last one installed
	Available string // "" = up to date; set by CheckBrewUpdate only
	Pinned    bool   // held at its version: brew upgrade refuses it
	Disabled  bool   // the formula can no longer be installed
}

// A cask can share the formula's name — Homebrew has a cask omlx beside the
// jundot/omlx formula, and asks about the cask from a bare name — so the reads
// pass --formula to say what they mean. `brew list --versions` reads the Cellar
// whatever the name means, and `brew upgrade` already passes --formula.
const brewFormulaFlag = "--formula"

// BrewInfo reads what is installed, from Homebrew's local state only. It
// answers ErrNotBrew when Homebrew did not install spec's engine; any other
// error means that Homebrew gave no answer.
func BrewInfo(ctx context.Context, r Runner, spec ServiceSpec) (BrewPackage, error) {
	if spec.BrewFormula == "" {
		return BrewPackage{}, ErrNotBrew
	}
	brew := findBrew(r)
	if brew == "" {
		return BrewPackage{}, ErrNotBrew
	}
	ctx, cancel := context.WithTimeout(ctx, serviceTimeout)
	defer cancel()
	out, err := r.Output(ctx, brew, "list", "--versions", spec.BrewFormula)
	if noAnswer(ctx, err) || brewError(err) {
		return BrewPackage{}, fmt.Errorf("brew list: %w", err)
	}
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return BrewPackage{}, ErrNotBrew
	}
	var info struct {
		Formulae []struct {
			LinkedKeg string `json:"linked_keg"`
			Pinned    bool   `json:"pinned"`
			Disabled  bool   `json:"disabled"`
			Installed []struct {
				Version string `json:"version"`
			} `json:"installed"`
		} `json:"formulae"`
	}
	if err := brewJSON(ctx, r, &info, brew, "info", "--json=v2", brewFormulaFlag, spec.BrewFormula); err != nil {
		return BrewPackage{}, err
	}
	if len(info.Formulae) == 0 || len(info.Formulae[0].Installed) == 0 {
		return BrewPackage{}, errors.New("brew info did not name an installed version")
	}
	f := info.Formulae[0]
	p := BrewPackage{Installed: f.LinkedKeg, Pinned: f.Pinned, Disabled: f.Disabled}
	if p.Installed == "" {
		p.Installed = f.Installed[len(f.Installed)-1].Version
	}
	return p, nil
}

// CheckBrewUpdate fetches Homebrew's package lists and reports whether they
// have a newer version. It upgrades nothing. When the lists cannot be
// fetched that is the error: the old ones cannot show that it is current.
func CheckBrewUpdate(ctx context.Context, r Runner, spec ServiceSpec) (BrewPackage, error) {
	if _, err := BrewInfo(ctx, r, spec); err != nil {
		return BrewPackage{}, err
	}
	brew := findBrew(r)
	if err := runBrew(ctx, r, brewRefreshTimeout, "brew update", brew, "update"); err != nil {
		return BrewPackage{}, err
	}
	return ReadBrewUpdate(ctx, r, spec)
}

// ReadBrewUpdate reports whether the lists as last fetched have a newer
// version: CheckBrewUpdate for one more package, without fetching again.
func ReadBrewUpdate(ctx context.Context, r Runner, spec ServiceSpec) (BrewPackage, error) {
	p, err := BrewInfo(ctx, r, spec)
	if err != nil {
		return BrewPackage{}, err
	}
	brew := findBrew(r)
	ctx, cancel := context.WithTimeout(ctx, serviceTimeout)
	defer cancel()
	var old struct {
		Formulae *[]struct {
			Current string `json:"current_version"`
		} `json:"formulae"`
	}
	if err := brewJSON(ctx, r, &old, brew, "outdated", "--json=v2", brewFormulaFlag, spec.BrewFormula); err != nil {
		return BrewPackage{}, err
	}
	if old.Formulae == nil {
		return BrewPackage{}, errors.New("brew outdated gave no list")
	}
	if len(*old.Formulae) > 0 {
		p.Available = (*old.Formulae)[0].Current
	}
	return p, nil
}

// BrewUpgrade builds and installs the newest version the fetched lists have,
// with the options the engine was installed with. Homebrew's cleanup is off:
// the version that is running keeps its files until it is restarted.
func BrewUpgrade(ctx context.Context, r Runner, spec ServiceSpec) error {
	brew := findBrew(r)
	if brew == "" || spec.BrewFormula == "" {
		return ErrNotBrew
	}
	return runBrew(ctx, r, brewUpgradeTimeout, "brew upgrade", "/usr/bin/env",
		"HOMEBREW_NO_INSTALL_CLEANUP=1", "HOMEBREW_NO_AUTO_UPDATE=1",
		brew, "upgrade", "--yes", "--formula", spec.BrewFormula)
}

// brewJSON reads a brew command's JSON into v. The exit code does not decide:
// `brew outdated <formula>` exits 1 because there is an update.
func brewJSON(ctx context.Context, r Runner, v any, brew string, args ...string) error {
	out, err := r.Output(ctx, brew, args...)
	jerr := json.Unmarshal(out, v)
	switch {
	case jerr == nil:
		return nil
	case err != nil:
		return fmt.Errorf("brew %s: %w", args[0], err)
	}
	return fmt.Errorf("brew %s: %w", args[0], jerr)
}

// runBrew runs one long command, quoting the end of what it said if it fails.
func runBrew(ctx context.Context, r Runner, limit time.Duration, what, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, err := r.Run(ctx, name, args...)
	if err == nil {
		return nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s did not finish within %s", what, limit)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	tail := strings.Join(lines[max(0, len(lines)-brewTailLines):], "\n")
	if tail == "" {
		return fmt.Errorf("%s: %w", what, err)
	}
	return errors.New(tail)
}

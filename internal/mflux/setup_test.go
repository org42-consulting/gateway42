package mflux

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const installerFile = `model = "flux2-klein-4b"
quantize = 4
host = "127.0.0.1"
port = 8420
`

// writeConfig puts body at home's config.toml and returns its path.
func writeConfig(t *testing.T, home, body string) string {
	t.Helper()
	p := filepath.Join(home, ".config", "mfluxible", "config.toml")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadSetup(t *testing.T) {
	for _, c := range []struct {
		name, body string // body "" = no file
		want       Setup  // ConfigPath and ModelDir relative to home; "" = not checked
	}{
		{"the installer's file", installerFile, Setup{ConfigPath: ".config/mfluxible/config.toml", Model: "flux2-klein-4b", Quantize: "4", ModelDir: ".cache/mfluxible"}},
		{"no file", "", Setup{Quantize: "8", ModelDir: ".cache/mfluxible", Blocked: "mfluxible reads no config.toml here."}},
		{"a LoRA", installerFile + "lora_paths = [\"/loras/a.safetensors\"]\n", Setup{Model: "flux2-klein-4b", Quantize: "4", LoRA: true,
			Blocked: "mfluxible bakes a LoRA into its saved models here, so gateway42 cannot tell which are on this Mac."}},
		{"an empty LoRA list", installerFile + "lora_paths = []\n", Setup{Model: "flux2-klein-4b", Quantize: "4"}},
		{"no model line", "quantize = 4\n", Setup{Quantize: "4", Blocked: "config.toml has no model line gateway42 can read."}},
		{"a model only in [env]", "quantize = 4\n[env]\nmodel = \"x\"\n", Setup{Quantize: "4", Blocked: "config.toml has no model line gateway42 can read."}},
		{"an unreadable model line", "model = \"flux2-klein-4b\n", Setup{Quantize: "8", Blocked: "config.toml has no model line gateway42 can read."}},
		{"quotes, spaces and comments", "# mine\n  model   =   'krea-dev'   # the big one\n", Setup{Model: "krea-dev", Quantize: "8"}},
		{"no quantization", "model = \"z-image-turbo\"\nquantize = \"none\"\n", Setup{Model: "z-image-turbo", Quantize: "full"}},
		{"its own model folder", installerFile + "model_dir = \"~/models\"\n", Setup{Model: "flux2-klein-4b", Quantize: "4", ModelDir: "models"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			if c.body != "" {
				writeConfig(t, home, c.body)
			}
			got, err := ReadSetup(home, map[string]string{})
			if err != nil {
				t.Fatal(err)
			}
			if c.want.ConfigPath != "" && got.ConfigPath != filepath.Join(home, c.want.ConfigPath) {
				t.Errorf("ConfigPath = %q", got.ConfigPath)
			}
			if c.want.ModelDir != "" && got.ModelDir != filepath.Join(home, c.want.ModelDir) {
				t.Errorf("ModelDir = %q", got.ModelDir)
			}
			if got.Model != c.want.Model || got.Quantize != c.want.Quantize || got.LoRA != c.want.LoRA || got.Blocked != c.want.Blocked {
				t.Errorf("Setup = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestSetupFollowsTheAgentEnvironment(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, installerFile+"model_dir = \"~/from-file\"\n")
	other := filepath.Join(home, "other.toml")
	if err := os.WriteFile(other, []byte("model = \"krea-dev\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgHome := filepath.Join(home, "cfg")
	if err := os.MkdirAll(filepath.Join(cfgHome, "mfluxible"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgHome, "mfluxible", "config.toml"), []byte("model = \"flux2-klein-9b\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		env   map[string]string
		check func(Setup) bool
	}{
		{map[string]string{"MFLUXIBLE_MODEL": "flux2-klein-4b"}, func(s Setup) bool {
			return s.Blocked == "The launchd agent sets MFLUXIBLE_MODEL, so config.toml does not decide the model. Org42 can change it."
		}},
		{map[string]string{"MFLUXIBLE_CONFIG": "none"}, func(s Setup) bool { return s.Blocked == "mfluxible reads no config.toml here." }},
		{map[string]string{"MFLUXIBLE_CONFIG": "~/other.toml"}, func(s Setup) bool { return s.ConfigPath == other && s.Model == "krea-dev" }},
		{map[string]string{"XDG_CONFIG_HOME": cfgHome}, func(s Setup) bool { return s.Model == "flux2-klein-9b" }},
		{map[string]string{"MFLUXIBLE_QUANTIZE": "8"}, func(s Setup) bool { return s.Quantize == "8" }},
		{map[string]string{"MFLUXIBLE_QUANTIZE": "None"}, func(s Setup) bool { return s.Quantize == "full" }},
		{map[string]string{"MFLUXIBLE_MODEL_DIR": "~/env-models"}, func(s Setup) bool { return s.ModelDir == filepath.Join(home, "env-models") }},
		{map[string]string{"MFLUXIBLE_LORA_PATHS": "/loras/a.safetensors"}, func(s Setup) bool { return s.LoRA && s.Blocked != "" }},
	} {
		got, err := ReadSetup(home, c.env)
		if err != nil || !c.check(got) {
			t.Errorf("env %v: %+v, %v", c.env, got, err)
		}
	}
	// The cache folder follows XDG_CACHE_HOME when the file names none; a
	// relative one is ignored, as the XDG rules say.
	plain := t.TempDir()
	writeConfig(t, plain, installerFile)
	if s, _ := ReadSetup(plain, map[string]string{"XDG_CACHE_HOME": "/srv/cache"}); s.ModelDir != "/srv/cache/mfluxible" {
		t.Errorf("XDG_CACHE_HOME: ModelDir = %q", s.ModelDir)
	}
	if s, _ := ReadSetup(plain, map[string]string{"XDG_CACHE_HOME": "cache"}); s.ModelDir != filepath.Join(plain, ".cache", "mfluxible") {
		t.Errorf("a relative XDG_CACHE_HOME: ModelDir = %q", s.ModelDir)
	}
}

// saved makes a saved model folder under dir, with the marker when marked.
func saved(t *testing.T, dir, name string, marked bool, size int) {
	t.Helper()
	tr := filepath.Join(dir, name, "transformer")
	if err := os.MkdirAll(tr, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tr, "0.safetensors"), make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	if marked {
		if err := os.WriteFile(filepath.Join(tr, "model.safetensors.index.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnDisk(t *testing.T) {
	dir := t.TempDir()
	saved(t, dir, "flux2-klein-9b-q4", true, 1000)
	saved(t, dir, "flux2-klein-4b-q4", false, 1000)
	saved(t, dir, "z-image-turbo-qfull", true, 500)
	s := Setup{ModelDir: dir, Quantize: "4"}
	if n, ok := s.OnDisk("flux2-klein-9b"); !ok || n != 1002 {
		t.Errorf("complete folder: %d, %v; want 1002 bytes", n, ok)
	}
	if _, ok := s.OnDisk("flux2-klein-4b"); ok {
		t.Error("a folder without the marker counts as on disk")
	}
	if _, ok := s.OnDisk("krea-dev"); ok {
		t.Error("a missing folder counts as on disk")
	}
	if _, ok := s.OnDisk("../flux2-klein-9b-q4"); ok {
		t.Error("a key with a path in it counts as on disk")
	}
	if n, ok := (Setup{ModelDir: dir, Quantize: "full"}).OnDisk("z-image-turbo"); !ok || n != 502 {
		t.Errorf("full precision: %d, %v", n, ok)
	}
}

var t0 = time.Date(2027, 1, 15, 10, 0, 0, 0, time.Local)

func TestSwitchModelChangesOnlyTheModelLine(t *testing.T) {
	for _, c := range []struct{ before, after string }{
		{"model = \"a\"  # note\nquantize = 4\n", "model = \"b\"  # note\nquantize = 4\n"},
		{"model='a'\n", "model='b'\n"},
		{"  model   =   \"a\"\n", "  model   =   \"b\"\n"},
		{"host = \"x\"\nmodel = \"a\"\n\n[env]\nMODEL = \"x\"\nmodel = \"a\"\n", "host = \"x\"\nmodel = \"b\"\n\n[env]\nMODEL = \"x\"\nmodel = \"a\"\n"},
		{"model = \"a\"", "model = \"b\""}, // no newline at the end
	} {
		dir := t.TempDir()
		p := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(p, []byte(c.before), 0o600); err != nil {
			t.Fatal(err)
		}
		backup, err := SwitchModel(p, "b", t0)
		if err != nil {
			t.Fatalf("%q: %v", c.before, err)
		}
		got, _ := os.ReadFile(p)
		if string(got) != c.after {
			t.Errorf("%q became %q, want %q", c.before, got, c.after)
		}
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Errorf("mode %v, want 0600", fi.Mode().Perm())
		}
		if backup != p+".bak-20270115-100000" {
			t.Errorf("backup %q", backup)
		}
		if old, _ := os.ReadFile(backup); string(old) != c.before {
			t.Errorf("backup holds %q", old)
		}
		if err := Restore(p, backup); err != nil {
			t.Fatal(err)
		}
		if back, _ := os.ReadFile(p); string(back) != c.before {
			t.Errorf("restored %q", back)
		}
	}
}

func TestSwitchModelRefusesWhatItCannotRead(t *testing.T) {
	for _, body := range []string{"quantize = 4\n", "model = \"a\n", "[env]\nmodel = \"a\"\n"} {
		dir := t.TempDir()
		p := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := SwitchModel(p, "b", t0); err == nil {
			t.Errorf("%q was switched", body)
		}
		if got, _ := os.ReadFile(p); string(got) != body {
			t.Errorf("%q became %q", body, got)
		}
		if m, _ := filepath.Glob(p + ".bak-*"); len(m) != 0 {
			t.Errorf("%q left a backup %v", body, m)
		}
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	_ = os.WriteFile(p, []byte(installerFile), 0o644)
	if _, err := SwitchModel(p, "b\"\nport = 1", t0); err == nil {
		t.Error("a key with a quote and a newline was written")
	}
}

func TestSwitchModelBacksUpFirst(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(p, []byte(installerFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	_, err := SwitchModel(p, "flux2-klein-9b", t0)
	if !errors.Is(err, ErrBackup) {
		t.Errorf("err = %v, want ErrBackup", err)
	}
	if got, _ := os.ReadFile(p); string(got) != installerFile {
		t.Errorf("the file changed: %q", got)
	}
}

// plutilRunner answers plutil with out, or fails with exit code 1 when out
// is "".
type plutilRunner struct{ out, asked string }

func (*plutilRunner) LookPath(string) (string, error) { return "", exec.ErrNotFound }
func (*plutilRunner) Exists(string) bool              { return true }
func (*plutilRunner) Run(context.Context, string, ...string) ([]byte, error) {
	return nil, nil
}
func (p *plutilRunner) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	p.asked = strings.Join(append([]string{name}, args...), " ")
	if p.out == "" {
		return exec.Command("sh", "-c", "exit 1").Output()
	}
	return []byte(p.out), nil
}

func TestAgentEnv(t *testing.T) {
	r := &plutilRunner{out: `{"MFLUXIBLE_MODEL":"flux2-klein-4b","MFLUXIBLE_PORT":8420}`}
	env, err := AgentEnv(context.Background(), r, "/x/nl.org42.mfluxible.plist")
	if err != nil || env["MFLUXIBLE_MODEL"] != "flux2-klein-4b" || env["MFLUXIBLE_PORT"] != "8420" {
		t.Errorf("env = %v, %v", env, err)
	}
	if r.asked != "plutil -extract EnvironmentVariables json -o - /x/nl.org42.mfluxible.plist" {
		t.Errorf("asked %q", r.asked)
	}
	if env, err := AgentEnv(context.Background(), &plutilRunner{}, "/x/p.plist"); err != nil || len(env) != 0 {
		t.Errorf("no EnvironmentVariables: %v, %v; want an empty map", env, err)
	}
}

// Package mflux reads and changes what decides which image model mfluxible
// runs on this Mac: its config.toml, the launchd agent's environment, and the
// models it has saved. It follows mfluxible 0.9.3's own rules (config.py,
// engine.py, runtime.py): the real environment beats the file; the file is
// found through MFLUXIBLE_CONFIG, else $XDG_CONFIG_HOME/mfluxible/config.toml;
// a saved model is <model_dir>/<key>-q<bits|full>, complete when it holds
// transformer/model.safetensors.index.json.
//
// gateway42 writes only config.toml, after a backup next to it, and never
// deletes a backup.
package mflux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"gateway42/internal/host"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Setup is what decides which image model mfluxible runs.
type Setup struct {
	ConfigPath string // the file mfluxible reads; "" = none
	Model      string // the top-level model value
	Quantize   string // as the saved folder names it: "4", "8" or "full"
	ModelDir   string // where saved models live
	LoRA       bool   // lora_paths set
	Blocked    string // why switching is not possible here; "" = it is
}

// The reasons a switch is not offered.
const (
	blockedEnvModel = "The launchd agent sets MFLUXIBLE_MODEL, so config.toml does not decide the model. Org42 can change it."
	blockedNoFile   = "mfluxible reads no config.toml here."
	blockedLoRA     = "mfluxible bakes a LoRA into its saved models here, so gateway42 cannot tell which are on this Mac."
	blockedNoModel  = "config.toml has no model line gateway42 can read."
)

// ErrBackup is SwitchModel failing before it changed anything: the backup
// could not be written.
var ErrBackup = errors.New("config.toml could not be backed up")

// ReadSetup works out mfluxible's setup from home (what "~" means) and env,
// the launchd agent's EnvironmentVariables. A file it cannot read at all is an
// error; one without what a switch needs sets Blocked.
func ReadSetup(home string, env map[string]string) (Setup, error) {
	s := Setup{}
	file := map[string]value{}
	path, discovery := configPath(home, env)
	if path != "" {
		b, err := os.ReadFile(path)
		switch {
		case err == nil:
			s.ConfigPath = path
			file = topLevel(string(b))
		case errors.Is(err, fs.ErrNotExist):
		default:
			return Setup{}, err
		}
	}
	get := func(key string) (string, bool) {
		if v, ok := env["MFLUXIBLE_"+strings.ToUpper(key)]; ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v), true
		}
		if v, ok := file[key]; ok && v.ok {
			return v.text, true
		}
		return "", false
	}

	s.Quantize = "8" // runtime.py's default
	if q, ok := get("quantize"); ok {
		s.Quantize = q
	}
	if strings.EqualFold(s.Quantize, "none") {
		s.Quantize = "full"
	}
	if d, ok := get("model_dir"); ok {
		s.ModelDir = expand(d, home)
	} else {
		s.ModelDir = filepath.Join(xdgHome(env, "XDG_CACHE_HOME", home, ".cache"), "mfluxible")
	}
	if l, ok := env["MFLUXIBLE_LORA_PATHS"]; ok && strings.TrimSpace(l) != "" {
		s.LoRA = true
	} else if v, ok := file["lora_paths"]; ok && (!v.ok || v.text != "") {
		s.LoRA = true
	}
	if v, ok := file["model"]; ok && v.ok && v.text != "" {
		s.Model = v.text
	}

	_, envModel := env["MFLUXIBLE_MODEL"]
	switch {
	case envModel:
		s.Blocked = blockedEnvModel
	case !discovery || s.ConfigPath == "":
		s.Blocked = blockedNoFile
	case s.LoRA:
		s.Blocked = blockedLoRA
	case s.Model == "":
		s.Blocked = blockedNoModel
	}
	return s, nil
}

// configPath is the file mfluxible reads: MFLUXIBLE_CONFIG, else the user
// file under $XDG_CONFIG_HOME. discovery is false when MFLUXIBLE_CONFIG=none
// turned files off. (./mfluxible.toml in the agent's working folder and a
// --config argument are not looked at: the installer uses neither.)
func configPath(home string, env map[string]string) (path string, discovery bool) {
	if named := strings.TrimSpace(env["MFLUXIBLE_CONFIG"]); named != "" {
		if strings.EqualFold(named, "none") {
			return "", false
		}
		return expand(named, home), true
	}
	return filepath.Join(xdgHome(env, "XDG_CONFIG_HOME", home, ".config"), "mfluxible", "config.toml"), true
}

// xdgHome is an XDG base folder: the variable when it is an absolute path
// (the XDG rule), else home/fallback.
func xdgHome(env map[string]string, variable, home, fallback string) string {
	if v := strings.TrimSpace(env[variable]); filepath.IsAbs(v) {
		return v
	}
	return filepath.Join(home, fallback)
}

// expand reads a leading "~" as home.
func expand(p, home string) string {
	if p == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return p
}

// value is a top-level value as read: ok false when the line could not be read.
type value struct {
	text string
	ok   bool
}

// line is one top-level `key = value` line and where its value sits.
type line struct {
	key        string
	val        value
	start, end int // the value's bytes in the line, quotes included
}

var keyLine = regexp.MustCompile(`^\s*([A-Za-z0-9_-]+)\s*=\s*`)

// parseLine reads `key = value  # comment`: a value in double or single
// quotes, a bare number or word, or an array, which counts as set unless it
// is "[]". ok is false for a line that is not a key line at all.
func parseLine(s string) (line, bool) {
	m := keyLine.FindStringSubmatchIndex(s)
	if m == nil {
		return line{}, false
	}
	l := line{key: s[m[2]:m[3]], start: m[1]}
	rest := s[m[1]:]
	switch {
	case rest == "":
	case rest[0] == '"' || rest[0] == '\'':
		if i := strings.IndexByte(rest[1:], rest[0]); i >= 0 && afterIsComment(rest[i+2:]) {
			l.val, l.end = value{rest[1 : i+1], true}, l.start+i+2
		}
	case rest[0] == '[':
		if i := strings.IndexByte(rest, ']'); i >= 0 && afterIsComment(rest[i+1:]) {
			inner := strings.TrimSpace(rest[1:i])
			l.val, l.end = value{inner, true}, l.start+i+1
		}
	default:
		word := rest
		if i := strings.IndexByte(word, '#'); i >= 0 {
			word = word[:i]
		}
		word = strings.TrimRight(word, " \t")
		if word != "" && !strings.ContainsAny(word, `"' `) {
			l.val, l.end = value{word, true}, l.start+len(word)
		}
	}
	return l, true
}

// afterIsComment reports whether what follows a value is nothing or a comment.
func afterIsComment(s string) bool {
	s = strings.TrimLeft(s, " \t")
	return s == "" || s[0] == '#'
}

// topLevel reads the file's top-level keys: lines before the first [table].
func topLevel(body string) map[string]value {
	out := map[string]value{}
	for _, raw := range strings.Split(body, "\n") {
		t := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if strings.HasPrefix(t, "[") {
			break
		}
		if l, ok := parseLine(strings.TrimSuffix(raw, "\r")); ok {
			if _, seen := out[l.key]; !seen {
				out[l.key] = l.val
			}
		}
	}
	return out
}

// validKey is what a model key may hold: mfluxible's keys are words joined
// by hyphens, and nothing that could leave the quotes.
var validKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// savedDir is key's saved folder, or "" for a key that cannot be one.
func (s Setup) savedDir(key string) string {
	if !validKey.MatchString(key) || strings.Contains(key, "..") || s.ModelDir == "" {
		return ""
	}
	return filepath.Join(s.ModelDir, key+"-q"+s.Quantize)
}

// OnDisk reports whether key's saved folder is complete, and its size.
func (s Setup) OnDisk(key string) (int64, bool) {
	dir := s.savedDir(key)
	if dir == "" {
		return 0, false
	}
	if fi, err := os.Stat(filepath.Join(dir, "transformer", "model.safetensors.index.json")); err != nil || fi.IsDir() {
		return 0, false
	}
	var size int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // what cannot be read is left out of the size
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				size += fi.Size()
			}
		}
		return nil
	})
	return size, true
}

// SwitchModel backs the file up, then rewrites only the model value, atomically, keeping its mode.
func SwitchModel(path, key string, now time.Time) (backup string, err error) {
	if !validKey.MatchString(key) {
		return "", fmt.Errorf("%q is not a model key", key)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	body := string(b)
	lines := strings.SplitAfter(body, "\n")
	at := -1
	for i, raw := range lines {
		text := strings.TrimRight(raw, "\r\n")
		if strings.HasPrefix(strings.TrimSpace(text), "[") {
			break
		}
		if l, ok := parseLine(text); ok && l.key == "model" {
			if !l.val.ok || l.val.text == "" {
				return "", errors.New("config.toml's model line cannot be read")
			}
			quote := ""
			if c := text[l.start]; c == '"' || c == '\'' {
				quote = string(c)
			}
			lines[i] = text[:l.start] + quote + key + quote + text[l.end:] + raw[len(text):]
			at = i
			break
		}
	}
	if at < 0 {
		return "", errors.New("config.toml has no model line")
	}

	backup, err = writeBackup(path, b, fi.Mode().Perm(), now)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrBackup, err)
	}
	if err := writeAtomic(path, []byte(strings.Join(lines, "")), fi.Mode().Perm()); err != nil {
		return backup, err
	}
	return backup, nil
}

// writeBackup writes the old file as path.bak-YYYYMMDD-HHMMSS (the
// installer's name), never over an existing backup.
func writeBackup(path string, b []byte, mode fs.FileMode, now time.Time) (string, error) {
	base := path + ".bak-" + now.Format("20060102-150405")
	for i := 0; i < 10; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err := f.Write(b); err != nil {
			_ = f.Close()
			_ = os.Remove(name)
			return "", err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return "", err
		}
		return name, f.Close()
	}
	return "", errors.New("too many backups this second")
}

// writeAtomic replaces path with b: a temporary file next to it, renamed over it.
func writeAtomic(path string, b []byte, mode fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }() // gone after the rename
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Restore puts a backup back in place of path.
func Restore(path, backup string) error {
	b, err := os.ReadFile(backup)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	return writeAtomic(path, b, mode)
}

// AgentEnv reads the agent plist's EnvironmentVariables with
// `plutil -extract EnvironmentVariables json -o - <plist>`; none is an empty map.
func AgentEnv(ctx context.Context, r host.Runner, plist string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := r.Output(ctx, "plutil", "-extract", "EnvironmentVariables", "json", "-o", "-", plist)
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && ctx.Err() == nil:
		return map[string]string{}, nil // plutil says the plist has no such key
	case err != nil:
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("the agent's EnvironmentVariables: %w", err)
	}
	env := make(map[string]string, len(raw))
	for k, v := range raw {
		if s, ok := v.(string); ok {
			env[k] = s
		} else {
			env[k] = fmt.Sprint(v)
		}
	}
	return env, nil
}

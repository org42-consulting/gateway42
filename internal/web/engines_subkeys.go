package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"gateway42/internal/engine"
	"gateway42/internal/httpx"
	"gateway42/internal/omlx"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gorilla/mux"
)

// Sub-keys on the Settings tab. A sub-key's value reaches the browser once, in
// the answer to create or rotate; afterwards the page names it by
// fingerprint, and the server looks the key up from oMLX when acting on it.

// SubKeyRow is one sub-key as the Settings tab shows it: never the key itself.
type SubKeyRow struct {
	Fingerprint, Name, Tail, CreatedAt string
}

// subKeyResult is the answer to create and rotate: the new key, shown once.
type subKeyResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	Key     string `json:"key,omitempty"`
}

// subKeyFingerprint names a sub-key without revealing it.
func subKeyFingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:12]
}

// newSubKey makes a key; oMLX does not mint them.
func newSubKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "omlx-" + hex.EncodeToString(b)
}

func tailOf(key string) string {
	if len(key) <= 8 {
		return "…"
	}
	return "…" + key[len(key)-4:]
}

// subKeyRowsOf turns sub-keys into rows that never carry the key itself.
func subKeyRowsOf(keys []omlx.SubKey) []SubKeyRow {
	out := make([]SubKeyRow, 0, len(keys))
	for _, k := range keys {
		out = append(out, SubKeyRow{Fingerprint: subKeyFingerprint(k.Key), Name: k.Name, Tail: tailOf(k.Key), CreatedAt: k.CreatedAt})
	}
	return out
}

// subKeyTarget finds the sub-key whose fingerprint is {fp}, answering 404
// itself when there is none.
func (ws *Server) subKeyTarget(w http.ResponseWriter, r *http.Request, a *engine.OpenAICompatAdapter) (omlx.SubKey, bool) {
	keys, err := omlx.SubKeys(r.Context(), a)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, subKeyResult{Message: omlxErrMessage(err)})
		return omlx.SubKey{}, false
	}
	fp := mux.Vars(r)["fp"]
	for _, k := range keys {
		if subKeyFingerprint(k.Key) == fp {
			return k, true
		}
	}
	httpx.JSON(w, http.StatusNotFound, subKeyResult{Message: "Sub-key not found; it may have been deleted meanwhile"})
	return omlx.SubKey{}, false
}

func (ws *Server) handleCreateSubKey(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" || utf8.RuneCountInString(name) > 60 {
		httpx.JSON(w, http.StatusBadRequest, subKeyResult{Message: "Give the sub-key a name (up to 60 characters)"})
		return
	}
	key := newSubKey()
	err := omlx.CreateSubKey(r.Context(), a, key, name)
	slog.Info("omlx admin action", "engine", id, "action", "subkey-create", "target", name, "fingerprint", subKeyFingerprint(key), "ok", err == nil)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, subKeyResult{Message: omlxErrMessage(err)})
		return
	}
	httpx.JSON(w, http.StatusOK, subKeyResult{OK: true, Key: key, Message: "Sub-key “" + name + "” created. Copy it now: it is not shown again."})
}

func (ws *Server) handleSubKeyAction(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	old, ok := ws.subKeyTarget(w, r, a)
	if !ok {
		return
	}
	switch mux.Vars(r)["act"] {
	case "delete":
		err := omlx.DeleteSubKey(r.Context(), a, old.Key)
		slog.Info("omlx admin action", "engine", id, "action", "subkey-delete", "target", old.Name, "fingerprint", subKeyFingerprint(old.Key), "ok", err == nil)
		if err != nil {
			httpx.JSON(w, http.StatusBadGateway, subKeyResult{Message: omlxErrMessage(err)})
			return
		}
		httpx.JSON(w, http.StatusOK, subKeyResult{OK: true, Message: "Sub-key “" + old.Name + "” deleted"})
	case "rotate":
		// The new key exists before the old one goes, so a failure halfway
		// leaves both working rather than neither.
		key := newSubKey()
		err := omlx.CreateSubKey(r.Context(), a, key, old.Name)
		if err == nil {
			err = omlx.DeleteSubKey(r.Context(), a, old.Key)
			if err != nil {
				slog.Info("omlx admin action", "engine", id, "action", "subkey-rotate", "target", old.Name, "ok", false, "stage", "delete old")
				httpx.JSON(w, http.StatusBadGateway, subKeyResult{Key: key,
					Message: "The new key was created but the old one could not be deleted (" + omlxErrMessage(err) + "). Copy the new key now; delete the old one by hand."})
				return
			}
		}
		slog.Info("omlx admin action", "engine", id, "action", "subkey-rotate", "target", old.Name, "fingerprint", subKeyFingerprint(key), "ok", err == nil)
		if err != nil {
			httpx.JSON(w, http.StatusBadGateway, subKeyResult{Message: omlxErrMessage(err)})
			return
		}
		httpx.JSON(w, http.StatusOK, subKeyResult{OK: true, Key: key, Message: "Sub-key “" + old.Name + "” rotated. Copy the new key now: it is not shown again."})
	default:
		httpx.JSON(w, http.StatusBadRequest, subKeyResult{Message: "Unknown action"})
	}
}

package web

// oMLX model management.
//
// oMLX is the gateway's first-class engine. Beyond the OpenAI-compatible
// inference API every engine shares, the admin pages manage its models
// through oMLX's own API, authenticated with the engine's API key (oMLX
// accepts its main API key as a Bearer token on its admin routes):
//
//   - status:   GET  /v1/models/status            loaded / loading, size
//   - search:   GET  /admin/api/hf/search          Hugging Face, MLX models
//   - download: POST /admin/api/hf/download        a background task, whose
//     progress is GET /admin/api/hf/tasks
//   - delete:   DELETE /admin/api/hf/models/{id}   weights removed from disk
//   - load / unload: POST /v1/models/{id}/load | /unload
//
// These replace the Ollama search (ollama.com), pull and delete the gateway
// had before Ollama support was replaced by oMLX. Downloads put weights on
// the engine's disk; the admin session (and CSRF) guards every action.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/httpx"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ── Model status ─────────────────────────────────────────────────────────────

// ── Search ───────────────────────────────────────────────────────────────────

// handleOMLXSearch serves GET /admin/omlx-search?q=…[&engine_id=…]: MLX
// models on Hugging Face, searched by the oMLX engine.
func (ws *Server) handleOMLXSearch(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "Search query required"})
		return
	}
	engineID, _ := strconv.Atoi(r.URL.Query().Get("engine_id"))
	a := ws.engines.OMLXEngine(engineID)
	if a == nil {
		httpx.JSON(w, http.StatusOK, map[string]string{"error": ws.engines.NoOMLXEngineError("No oMLX engine configured")})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var body struct {
		Models []struct {
			RepoID        string `json:"repo_id"`
			SizeFormatted string `json:"size_formatted"`
			Downloads     int    `json:"downloads"`
		} `json:"models"`
	}
	path := "/admin/api/hf/search?" + url.Values{"q": {q}, "limit": {"30"}, "sort": {"trending"}}.Encode()
	if err := engine.OMLXJSON(ctx, a, http.MethodGet, path, nil, &body); err != nil {
		slog.Warn("omlx search", "q", q, "engine", a.Name(), "err", err)
		httpx.JSON(w, http.StatusOK, map[string]string{"error": hubErrMessage(err)})
		return
	}
	results := make([]engine.ModelDetail, 0, len(body.Models))
	for _, m := range body.Models {
		results = append(results, engine.ModelDetail{Name: m.RepoID, Size: m.SizeFormatted, Downloads: m.Downloads})
	}
	httpx.JSON(w, http.StatusOK, map[string]interface{}{"results": results})
}

// omlxErrMessage words an engine failure for the admin page, with what to do
// about it when that is known and not already said.
func omlxErrMessage(err error) string {
	msg := omlxErrText(err)
	about := msg
	var ue *engine.UpstreamStatusError
	if errors.As(err, &ue) {
		about = fmt.Sprintf("http %d: %s", ue.Status, ue.Message)
	}
	hint := errorHint(about)
	if hint == "" || saysWhatToDo(msg) {
		return msg
	}
	return strings.TrimRight(msg, ". ") + ". " + hint
}

// hubErrMessage words the failure of a search or a download. What oMLX answers
// there is about Hugging Face, and the hints are about oMLX and its models; they
// hold only when oMLX itself could not be asked.
func hubErrMessage(err error) string {
	var ue *engine.UpstreamStatusError
	if errors.As(err, &ue) {
		return omlxErrText(err)
	}
	return omlxErrMessage(err)
}

// omlxErrText is the failure alone, for use inside another sentence.
func omlxErrText(err error) string {
	var ue *engine.UpstreamStatusError
	if errors.As(err, &ue) {
		switch {
		case ue.Status == 401 || ue.Status == 403:
			return "oMLX refused the request: check the engine's API key (the main oMLX key is needed for model management)"
		case ue.Message != "":
			return ue.Message
		}
		return fmt.Sprintf("oMLX returned %d", ue.Status)
	}
	return "Could not reach oMLX: " + err.Error()
}

// ── Download ─────────────────────────────────────────────────────────────────

// omlxDownloadPoll is how often a download's progress is read.
var omlxDownloadPoll = time.Second

// handleOMLXDownloadStream serves GET /admin/omlx-download-stream?repo_id=…
// [&engine_id=…]&_csrf=…: it starts a Hugging Face download on the oMLX
// engine and streams its progress as SSE frames {status, completed, total},
// ending with {status: "success"} or {error}, then [DONE]. It is a GET only
// because EventSource cannot send anything else, which is why it checks the
// CSRF token itself: the middleware exempts GETs.
//
// The download is oMLX's background task: a closed page stops the progress
// stream, not the download.
func (ws *Server) handleOMLXDownloadStream(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}
	if !ws.csrfQueryValid(r) {
		slog.Warn("csrf: rejected download", "ip", ws.clientIP(r))
		httpx.JSON(w, http.StatusForbidden,
			map[string]string{"error": "CSRF token missing or invalid — reload the page and retry."})
		return
	}
	repo := strings.TrimSpace(r.URL.Query().Get("repo_id"))
	follow := strings.TrimSpace(r.URL.Query().Get("task_id")) // a download already running
	if repo == "" && follow == "" {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "Model (repo_id) required"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", 500)
		return
	}
	// Headers first: every exit below writes an SSE frame, and a frame
	// written before these are set goes out as text/plain, which EventSource
	// rejects without ever showing the error it carried.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-cache")
	frame := func(v interface{}) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}
	finish := func(v interface{}) {
		frame(v)
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}

	engineID, _ := strconv.Atoi(r.URL.Query().Get("engine_id"))
	a := ws.engines.OMLXEngine(engineID)
	if a == nil {
		finish(map[string]string{"error": ws.engines.NoOMLXEngineError("No matching oMLX engine configured")})
		return
	}

	taskID := follow
	if follow == "" {
		var started struct {
			Task struct {
				TaskID string `json:"task_id"`
			} `json:"task"`
		}
		startCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		err := engine.OMLXJSON(startCtx, a, http.MethodPost, "/admin/api/hf/download", map[string]interface{}{"repo_id": repo}, &started)
		cancel()
		if err != nil {
			finish(map[string]string{"error": hubErrMessage(err)})
			return
		}
		taskID = started.Task.TaskID
		slog.Info("omlx download started", "repo", repo, "engine", a.Name(), "task", taskID)
		frame(map[string]interface{}{"status": "Download started"})
	}

	// Whatever the download achieved, the engine's model list may change;
	// dropping the probe cache makes a finished model routable at once.
	defer ws.engines.Changed()

	tick := time.NewTicker(omlxDownloadPoll)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
		pollCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		tasks, err := hfTasks(pollCtx, a)
		cancel()
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			finish(map[string]string{"error": "Lost track of the download: " + omlxErrMessage(err)})
			return
		}
		found := false
		for _, t := range tasks {
			if t.TaskID != taskID {
				continue
			}
			found = true
			if repo == "" {
				repo = t.RepoID
			}
			switch t.Status {
			case "completed":
				slog.Info("omlx download finished", "repo", repo, "engine", a.Name())
				finish(map[string]interface{}{"status": "success", "completed": t.TotalSize, "total": t.TotalSize})
				return
			case "failed", "cancelled":
				msg := t.Error
				if msg == "" {
					msg = "Download " + t.Status
				}
				finish(map[string]string{"error": msg})
				return
			}
			frame(map[string]interface{}{"status": t.Status, "completed": t.DownloadedSize, "total": t.TotalSize})
		}
		if !found {
			finish(map[string]string{"error": "oMLX no longer lists this download"})
			return
		}
	}
}

// hfTask is one oMLX download task, as GET /admin/api/hf/tasks lists it.
type hfTask struct {
	TaskID         string  `json:"task_id"`
	RepoID         string  `json:"repo_id"`
	Status         string  `json:"status"` // pending, downloading, completed, failed, cancelled
	Progress       float64 `json:"progress"`
	TotalSize      int64   `json:"total_size"`
	DownloadedSize int64   `json:"downloaded_size"`
	Error          string  `json:"error"`
}

func hfTasks(ctx context.Context, a *engine.OpenAICompatAdapter) ([]hfTask, error) {
	var out struct {
		Tasks []hfTask `json:"tasks"`
	}
	err := engine.OMLXJSON(ctx, a, http.MethodGet, "/admin/api/hf/tasks", nil, &out)
	return out.Tasks, err
}

// handleOMLXDownloads serves GET /admin/engines/{id}/downloads: the downloads
// oMLX is still running (pending or downloading). The download runs on oMLX
// whether or not a page watches it, so a reloaded Models tab asks here and
// follows each one by task id.
func (ws *Server) handleOMLXDownloads(w http.ResponseWriter, r *http.Request) {
	_, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	tasks, err := hfTasks(ctx, a)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, map[string]string{"error": omlxErrMessage(err)})
		return
	}
	type download struct {
		TaskID    string `json:"task_id"`
		RepoID    string `json:"repo_id"`
		Status    string `json:"status"`
		Completed int64  `json:"completed"`
		Total     int64  `json:"total"`
	}
	out := []download{}
	for _, t := range tasks {
		if t.Status == "pending" || t.Status == "downloading" {
			out = append(out, download{t.TaskID, t.RepoID, t.Status, t.DownloadedSize, t.TotalSize})
		}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"downloads": out})
}

// ── Delete, load, unload ─────────────────────────────────────────────────────

// handleOMLXModelAction serves POST /admin/omlx-model-action with model,
// engine_id and action = load | unload | delete.
func (ws *Server) handleOMLXModelAction(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.parseAdminForm(w, r, "/admin/settings-page") {
		return
	}
	back := func(category, msg string) {
		ws.addFlash(w, r, category, msg)
		http.Redirect(w, r, "/admin/settings-page", http.StatusFound)
	}
	model := strings.TrimSpace(r.FormValue("model"))
	action := r.FormValue("action")
	if model == "" {
		back("error", "Model name is required")
		return
	}
	wantID, _ := strconv.Atoi(r.FormValue("engine_id"))
	a := ws.engines.OMLXEngine(wantID)
	if a == nil {
		back("error", ws.engines.NoOMLXEngineError("No matching oMLX engine configured"))
		return
	}
	escaped := url.PathEscape(model)
	var method, path, done string
	timeout := 30 * time.Second
	switch action {
	case "load":
		// Blocks until the model is in memory, which for a large one takes
		// a while.
		method, path, done, timeout = http.MethodPost, "/v1/models/"+escaped+"/load", "loaded", 10*time.Minute
	case "unload":
		method, path, done = http.MethodPost, "/v1/models/"+escaped+"/unload", "unloaded"
	case "delete":
		method, path, done = http.MethodDelete, "/admin/api/hf/models/"+escaped, "deleted"
	default:
		back("error", "Unknown model action")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	if err := engine.OMLXJSON(ctx, a, method, path, nil, nil); err != nil {
		slog.Error("omlx model action", "action", action, "model", model, "engine", a.Name(), "err", err)
		back("error", fmt.Sprintf("Could not %s '%s': %s", action, model, omlxErrMessage(err)))
		return
	}
	// The model list (delete) or its status (load, unload) changed.
	ws.engines.Changed()
	slog.Info("omlx model action", "action", action, "model", model, "engine", a.Name())
	back("success", fmt.Sprintf("Model '%s' %s on %s.", model, done, a.Name()))
}

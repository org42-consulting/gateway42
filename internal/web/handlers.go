package web

// HTTP handlers for the admin web UI: session-cookie authenticated, HTML
// rendering, CSRF-protected form posts.
//
// The OpenAI-compatible /v1 surface lives in internal/api. Anything added
// here should render a page or mutate admin state; anything that answers an SDK
// client belongs there.

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"gateway42/internal/auth"
	"gateway42/internal/engine"
	"gateway42/internal/httpx"
	"gateway42/internal/logging"
	"gateway42/internal/monitor"
	"gateway42/internal/store"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/gorilla/sessions"
)

// ─────────────────────────────── Index / login ────────────────────────────────

// handleIndex renders the login page
func (ws *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	ws.renderPage(w, "login", LoginData{BaseData: ws.newBaseData(w, r)})
}

// handleLogout logs out the admin user
func (ws *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	sess := ws.getSession(r)
	sess.Values["admin"] = false
	if !saveSession(w, r, sess) {
		// The browser still holds a cookie asserting admin. Redirecting to the
		// login page would tell the operator they are logged out when they are
		// not, which is the one outcome worth a 500 to avoid.
		http.Error(w, "could not end session", http.StatusInternalServerError)
		return
	}
	slog.Info("Admin logged out")
	http.Redirect(w, r, "/", http.StatusFound)
}

// handleAdminLogin processes admin login requests
func (ws *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	password := r.FormValue("password")

	// Before the derive function, not after it: 260,000 PBKDF2 rounds is
	// exactly the work this guard exists to skip (see loginGuard in login_guard.go).
	if ok, retryAfter := ws.login.allow(time.Now()); !ok {
		// Round up once so the header and the message cannot disagree.
		secs := int((retryAfter + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		slog.Warn("admin login throttled", "ip", ws.clientIP(r), "retry_after_s", secs)
		// A plain 429 rather than this handler's usual flash-and-redirect: the
		// browser does not follow a redirect on a 429, so a flash would sit in
		// the session until some later page render and surface as stale advice
		// on an unrelated request — possibly the successful login that follows.
		http.Error(w, fmt.Sprintf("Too many failed attempts. Try again in %s.",
			time.Duration(secs)*time.Second), http.StatusTooManyRequests)
		return
	}

	admin, err := ws.store.Admin()
	if err != nil {
		// The gateway's own fault, not a wrong password. Counting it would let a
		// database hiccup spend the attempt budget and answer a server-side
		// problem with a 429.
		slog.Error("getAdmin", "err", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if admin == nil || !auth.VerifyPassword(admin.PasswordHash, password) {
		if lockout := ws.login.failed(time.Now()); lockout > 0 {
			slog.Warn("admin login locked out", "ip", ws.clientIP(r), "lockout", lockout)
		}
		ws.addFlash(w, r, "error", "Invalid password")
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	// The password was right, so any backlog of near-misses is cleared before
	// the session work below — which can itself fail, and a failed cookie save
	// is not a reason to hold the next attempt against the caller.
	ws.login.succeeded()

	sess := ws.getSession(r)
	sess.Values["admin"] = true
	sess.Options.MaxAge = ws.cfg.SessionTTL
	if !saveSession(w, r, sess) {
		// Redirecting to the panel would bounce straight back to the login page,
		// since the cookie granting access was never issued. Say so instead.
		http.Error(w, "could not start session", http.StatusInternalServerError)
		return
	}
	slog.Info("Admin logged in")
	// A login that just verified is the one moment the gateway knows the
	// account is still at factory settings: the submitted password matched
	// the stored hash, so if it is the well-known default, the hash is the
	// default's. Flip the flag here rather than at startup — an operator who
	// pre-set a different password is never nagged, and one who left the
	// default is nagged from their very first login.
	if auth.IsDefaultPassword(password) {
		ws.store.SetMustChangePassword(true)
		ws.addFlash(w, r, "error",
			"You logged in with the default admin password. Change it in Change Admin Password on the Settings page — until you do, the rest of the dashboard stays locked.")
		http.Redirect(w, r, changePasswordPage, http.StatusFound)
		return
	}
	http.Redirect(w, r, "/admin/panel", http.StatusFound)
}

// ─────────────────────────────── Admin panel ──────────────────────────────────

// visitGap: dashboard loads closer together than this are one visit.
const visitGap = 30 * time.Minute

// handleAdminPanel renders the dashboard: the daily check, then the token
// tables. Only this full page load moves "your last visit" on.
func (ws *Server) handleAdminPanel(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.requirePasswordChanged(w, r) {
		return
	}
	users, err := ws.store.AllUsers()
	if err != nil {
		slog.Error("getAllUsers", "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}

	now := time.Now()
	check := ws.dailyCheck(now, ws.visit(now))

	// Window comes from a query-string link, so it is validated against
	// usageWindows rather than parsed — the value reaches a SQL comparison.
	window := usageWindowFor(r.URL.Query().Get("usage"))
	since := now.UTC().Add(-24 * time.Hour * time.Duration(usageWindows[window].days)).Format(time.RFC3339)
	usage, err := ws.store.UsageByClient(since)

	var panel *UsagePanel
	if err != nil {
		// Leave the panel nil rather than rendering an empty one: a nil panel
		// says "usage unavailable", where an empty one would claim nobody
		// spent any tokens. The daily check above is the operational signal,
		// so the page still renders.
		slog.Error("getUsageByClient", "err", err, "window", window)
	} else {
		panel = buildUsagePanel(usage, window, len(users))
	}

	ws.renderPage(w, "dashboard", DashboardData{
		BaseData: ws.newBaseData(w, r),
		Check:    check,
		Usage:    panel,
		// Nil — not an empty slice — when no user has a budget: the template
		// tests {{if .QuotaRows}}, and a fully unlimited fleet renders no
		// panel at all. buildQuotaRows also returns nil on a pre-migration
		// database (the store's migration adds users.quota_daily_tokens at
		// startup), so the panel stays empty instead of the dashboard
		// erroring.
		QuotaRows:       ws.buildQuotaRows(users),
		QuotaResetLocal: quotaResetLocal(now, time.Local),
	})
}

// visit records a full load of the dashboard and returns where its timeline
// starts: the last load of the visit before, or "" on the first visit. A
// reload or a usage link stays in the same visit and keeps its timeline.
func (ws *Server) visit(now time.Time) string {
	read := func(key string) string {
		v, _, err := ws.store.Setting(key)
		if err != nil {
			slog.Warn("dashboard: last visit not read", "err", err)
		}
		return v
	}
	save := func(key, v string) {
		if err := ws.store.SetSetting(key, v); err != nil {
			slog.Warn("dashboard: last visit not saved", "err", err)
		}
	}
	last := read(lastVisitKey)
	save(lastVisitKey, now.Format(time.RFC3339))
	if t, err := time.Parse(time.RFC3339, last); err == nil && now.Sub(t) < visitGap {
		return read(visitStartKey)
	}
	save(visitStartKey, last)
	return last
}

// handleAdminPanelLive is the daily check alone, for the dashboard's 30 s
// refresh. It never moves the last visit, and the page says where its timeline
// starts (?since=): the stored visit is already this page's own load.
func (ws *Server) handleAdminPanelLive(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, 401, map[string]string{"error": "Unauthorized"})
		return
	}
	ws.renderPageFragment(w, "dashboard", "daily-check", ws.dailyCheck(time.Now(), r.URL.Query().Get("since")))
}

// dailyCheck builds the daily check from the monitor's latest readings, the
// alert timeline since visit (RFC 3339; the last 24 hours when it is empty,
// unreadable or not in the past) and today's request log. Anything it cannot
// read is said to be not available; it never waits on an engine.
func (ws *Server) dailyCheck(now time.Time, visit string) DailyCheck {
	in := dailyInput{Now: now, Loc: time.Local, FirstVisit: true, From: now.Add(-24 * time.Hour),
		Thresholds: monitor.LoadThresholds(ws.store)}
	if t, err := time.Parse(time.RFC3339, visit); err == nil && t.Before(now) {
		in.FirstVisit, in.From = false, t
	}
	if ws.monitor != nil {
		in.Snap, in.Interval = ws.monitor.Latest(), ws.monitor.Interval()
		in.Speeds = ws.modelSpeeds(in.Snap.Engines, now)
	}
	events, err := ws.store.AlertEvents(store.AlertQuery{From: in.From, To: now})
	if err != nil {
		slog.Error("dashboard: alert events", "err", err)
	}
	in.Events, in.EventsErr = events, err != nil

	y, m, d := now.In(in.Loc).Date()
	counts, err := ws.store.CountsSince(time.Date(y, m, d, 0, 0, 0, 0, in.Loc))
	if err != nil {
		slog.Error("dashboard: counts", "err", err)
	} else {
		in.Counts, in.CountsOK = counts, true
	}

	c := buildDailyCheck(in)
	if !in.FirstVisit {
		c.VisitFrom = visit
	}
	return c
}

// staleNote says when the figures on a page are from, if the monitor is late:
// it ticks in this process, so an old reading means a tick is stuck, and an
// old figure must not pass for a current one.
func staleNote(at time.Time, interval time.Duration, now time.Time, loc *time.Location) string {
	if at.IsZero() || interval <= 0 || now.Sub(at) <= 2*interval {
		return ""
	}
	return "These readings are from " + when(at, now, loc) + "; the next check is late."
}

// ─────────────────────────────── Settings page ────────────────────────────────

func (ws *Server) handleAdminSettingsPage(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	// No requirePasswordChanged here, on purpose: this page hosts the
	// Change Admin Password form and is changePasswordPage itself. Guarding
	// it would turn the lockout into a redirect loop with no exit — the flag
	// clears only in handleChangePassword, reachable only from this form.
	// The engine list and form live on the Engines page.
	ws.renderPage(w, "settings", SettingsData{
		BaseData:   ws.newBaseData(w, r),
		Alerts:     alertFields(monitor.LoadThresholds(ws.store)),
		CheckEvery: ws.checkEvery(),
	})
}

func (ws *Server) handleEngineTest(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	engines := ws.engines.Configs()
	if len(engines) == 0 {
		// Only saved engines are tested; say so.
		ws.addFlash(w, r, "error", "No engines saved yet. Test all only checks engines already added: click Add engine first.")
		http.Redirect(w, r, enginesPage, http.StatusFound)
		return
	}
	var results []string
	for _, e := range engines {
		adapter := ws.engines.Adapter(e.ID)
		if adapter == nil {
			results = append(results, fmt.Sprintf("%s: error (cached adapter missing)", e.Name))
			continue
		}
		status, err := adapter.Status()
		if err != nil {
			results = append(results, fmt.Sprintf("%s: failed (%v)", e.Name, err))
			continue
		}
		if status {
			results = append(results, fmt.Sprintf("%s: OK (%s)", e.Name, e.Type))
		} else {
			results = append(results, fmt.Sprintf("%s: not responding", e.Name))
		}
	}
	msg := strings.Join(results, "; ")
	if len(results) == 1 && strings.Contains(results[0], "OK") {
		ws.addFlash(w, r, "success", results[0])
	} else {
		ws.addFlash(w, r, "info", msg)
	}
	http.Redirect(w, r, enginesPage, http.StatusFound)
}

func (ws *Server) handleEngineSettings(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.parseAdminForm(w, r, enginesPage) {
		return
	}

	engineName := strings.TrimSpace(r.FormValue("engine_name"))
	apiKey := r.FormValue("api_key")
	editIDStr := r.FormValue("engine_id")

	// An error goes back to the form it came from.
	back := engineAddPage
	if id, err := strconv.Atoi(editIDStr); err == nil {
		back = engineSettingsPage(id)
	}

	engineType, baseURL, portInt, msg := engineFormFields(r)
	if msg != "" {
		ws.addFlash(w, r, "error", msg)
		http.Redirect(w, r, back, http.StatusFound)
		return
	}

	// Determine if editing existing or creating new.
	isEdit := editIDStr != ""
	var editID int
	if isEdit {
		var err error
		editID, err = strconv.Atoi(editIDStr)
		if err != nil {
			ws.addFlash(w, r, "error", "Invalid engine ID")
			http.Redirect(w, r, enginesPage, http.StatusFound)
			return
		}
	}

	engines, err := ws.engines.Load()
	if err != nil {
		slog.Error("getEngines", "err", err)
		ws.addFlash(w, r, "error", "Could not read the current engine list; nothing was changed")
		http.Redirect(w, r, back, http.StatusFound)
		return
	}

	if isEdit {
		// Update existing engine.
		found := false
		for i := range engines {
			if engines[i].ID == editID {
				applyEngineEdit(&engines[i], engineType, engineName, baseURL, portInt, apiKey)
				found = true
				break
			}
		}
		if !found {
			ws.addFlash(w, r, "error", "Engine not found")
			http.Redirect(w, r, enginesPage, http.StatusFound)
			return
		}
	} else {
		if engineName == "" {
			ws.addFlash(w, r, "error", "Engine name is required")
			http.Redirect(w, r, back, http.StatusFound)
			return
		}
		newID := 1
		for _, e := range engines {
			if e.ID >= newID {
				newID = e.ID + 1
			}
		}
		// Named ec, not cfg: cfg is the package-level Config global and
		// shadowing it here silently breaks every later cfg.* reference.
		ec := engine.Config{
			ID:      newID,
			Name:    engineName,
			Type:    engineType,
			BaseURL: baseURL,
		}
		ec.APIKey = apiKey
		engines = append(engines, ec)
		editID = newID
	}

	if err := ws.engines.Save(engines); err != nil {
		slog.Error("saveEngines", "err", err)
		ws.addFlash(w, r, "error", "Failed to save engine config")
		http.Redirect(w, r, back, http.StatusFound)
		return
	}

	action, done := "created", engineOverviewPage(editID)
	if isEdit {
		action, done = "updated", engineSettingsPage(editID)
	}
	slog.Info("Engine "+action, "id", editID, "type", engineType, "url", baseURL)
	ws.addFlash(w, r, "success", "Engine "+action)
	http.Redirect(w, r, done, http.StatusFound)
}

// applyEngineEdit merges a submitted edit form into an existing engine.
//
// Blank fields mean "keep", not "clear", for the two values the form cannot
// show back: the name is optional on edit, and the API key is never rendered
// into the page (it is a credential), so the admin always submits it empty
// unless they are replacing it. Overwriting with "" would silently strip an
// OpenAI-compatible engine's key on every unrelated edit.
//
// Fields that belong only to the other engine type are cleared on a type
// change, so a stale port or key cannot resurface if the type is switched back.
// engineFormFields reads and validates the engine form fields that saving and
// testing share. msg is the error to show the admin, empty when the fields are
// valid. Both engine types take their port in the base URL, so port is 0; it
// is kept in the signature for the callers that still pass it on.
func engineFormFields(r *http.Request) (engineType, baseURL string, port int, msg string) {
	engineType = r.FormValue("engine_type")
	baseURL = strings.TrimSpace(r.FormValue("base_url"))

	if !engine.KnownType(engineType) {
		return "", "", 0, "Invalid engine type"
	}
	if baseURL == "" {
		return "", "", 0, "Base URL is required"
	}
	return engineType, baseURL, 0, ""
}

// handleEngineTestDraft tests the engine settings typed into the form before
// they are saved. The page calls it with fetch and shows the answer next to
// the button, so the typed values stay in the form whatever the outcome.
func (ws *Server) handleEngineTestDraft(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	reply := func(ok bool, msg string) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": ok, "message": msg})
	}
	if !ws.IsAdmin(r) {
		w.WriteHeader(http.StatusUnauthorized)
		reply(false, "Session expired; log in again")
		return
	}
	if err := r.ParseForm(); err != nil {
		reply(false, "Could not read the form")
		return
	}
	engineType, baseURL, port, msg := engineFormFields(r)
	if msg != "" {
		reply(false, msg)
		return
	}

	// Build the config exactly as saving would. When editing, start from the
	// saved engine: a blank API key means "keep the current one", so the test
	// must use that key too, or it would fail where the saved engine works.
	ec := engine.Config{Name: "draft"}
	if id, err := strconv.Atoi(r.FormValue("engine_id")); err == nil {
		for _, e := range ws.engines.Configs() {
			if e.ID == id {
				ec = e
				break
			}
		}
	}
	applyEngineEdit(&ec, engineType, "", baseURL, port, r.FormValue("api_key"))

	adapter, err := ws.engines.NewEngine(ec)
	if err != nil {
		reply(false, err.Error())
		return
	}
	up, err := adapter.Status()
	if err != nil {
		reply(false, "Connection failed: "+err.Error())
		return
	}
	if !up {
		reply(false, "The engine answered, but does not report itself as ready")
		return
	}
	models, err := adapter.ListModels()
	if err != nil {
		reply(true, "Connected, but listing models failed: "+err.Error())
		return
	}
	reply(true, fmt.Sprintf("Connected. %d model(s) available.", len(models)))
}

func applyEngineEdit(e *engine.Config, engineType, name, baseURL string, port int, apiKey string) {
	e.Type = engineType
	e.BaseURL = baseURL
	if name != "" {
		e.Name = name
	}
	if apiKey != "" {
		e.APIKey = apiKey
	}
	e.Port = 0 // legacy field; both engine types carry the port in BaseURL
}

func (ws *Server) handleRemoveEngine(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.parseAdminForm(w, r, enginesPage) {
		return
	}

	editIDStr := r.FormValue("engine_id")
	if editIDStr == "" {
		ws.addFlash(w, r, "error", "Engine ID required")
		http.Redirect(w, r, enginesPage, http.StatusFound)
		return
	}

	editID, err := strconv.Atoi(editIDStr)
	if err != nil {
		ws.addFlash(w, r, "error", "Invalid engine ID")
		http.Redirect(w, r, enginesPage, http.StatusFound)
		return
	}

	engines, err := ws.engines.Load()
	if err != nil {
		slog.Error("getEngines", "err", err)
		ws.addFlash(w, r, "error", "Could not read the current engine list; nothing was changed")
		http.Redirect(w, r, engineSettingsPage(editID), http.StatusFound)
		return
	}
	var filtered []engine.Config
	for _, e := range engines {
		if e.ID != editID {
			filtered = append(filtered, e)
		}
	}

	if len(filtered) == len(engines) {
		ws.addFlash(w, r, "error", "Engine not found")
		http.Redirect(w, r, enginesPage, http.StatusFound)
		return
	}

	if err := ws.engines.Save(filtered); err != nil {
		slog.Error("saveEngines", "err", err)
		ws.addFlash(w, r, "error", "Failed to remove engine")
		http.Redirect(w, r, engineSettingsPage(editID), http.StatusFound)
		return
	}
	slog.Info("Engine removed", "id", editID)
	ws.addFlash(w, r, "success", "Engine removed")
	// The engine list's remove buttons name the engine the page was showing:
	// removing another one comes back to it, not to the first engine. Only
	// an engine ID is taken, so the field cannot send the admin elsewhere.
	to := enginesPage
	if shown, err := strconv.Atoi(r.FormValue("selected")); err == nil && shown != editID {
		for _, e := range filtered {
			if e.ID == shown {
				to = engineOverviewPage(shown)
				break
			}
		}
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// ─────────────────────────────── Model search ─────────────────────────────────

// ─────────────────────────────── Password change ──────────────────────────────

// changePasswordPage is the page the Change Admin Password form lives on. The
// form posts to /admin/change-password, but that route is the form's POST
// endpoint, not a page — no GET is registered for it, so a browser redirect
// there would land on a 405. Every redirect that must land the admin on the
// form therefore targets the settings page instead.
const changePasswordPage = "/admin/settings-page"

// requirePasswordChanged reports whether this request may serve content while
// the admin account still has the default password. While st.MustChangePassword()
// holds, the only thing the admin is allowed to do is change the password, so
// the caller redirects to changePasswordPage and stops.
//
// Deliberately exempt, and why:
//   - login and logout never call it (they must stay reachable — logout is the
//     escape hatch while locked);
//   - the settings page does not call it: it hosts the form, and it is the
//     redirect target above. Guarding it would loop the redirect onto itself
//     and leave the flag set forever, since only handleChangePassword clears
//     it, and that is only reachable from the form.
//
// The IsAdmin check is redundant with the callers' own check, which
// runs first — it exists so a future caller cannot drop that check and start
// bouncing anonymous visitors at the settings page.
func (ws *Server) requirePasswordChanged(w http.ResponseWriter, r *http.Request) bool {
	if !ws.IsAdmin(r) || !ws.store.MustChangePassword() {
		return true
	}
	http.Redirect(w, r, changePasswordPage, http.StatusFound)
	return false
}

func (ws *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.parseAdminForm(w, r, "/admin/settings-page") {
		return
	}
	current := r.FormValue("current")
	newPw := r.FormValue("new")
	confirm := r.FormValue("confirm")

	admin, err := ws.store.Admin()
	if err != nil || admin == nil || !auth.VerifyPassword(admin.PasswordHash, current) {
		ws.addFlash(w, r, "error", "Invalid current password")
		http.Redirect(w, r, "/admin/settings-page", http.StatusFound)
		return
	}
	if newPw != confirm {
		ws.addFlash(w, r, "error", "Passwords do not match")
		http.Redirect(w, r, "/admin/settings-page", http.StatusFound)
		return
	}
	valid, msg := auth.ValidatePassword(newPw)
	if !valid {
		ws.addFlash(w, r, "error", msg)
		http.Redirect(w, r, "/admin/settings-page", http.StatusFound)
		return
	}
	if err := ws.store.UpdateAdminPassword(admin.ID, auth.HashPassword(newPw)); err != nil {
		slog.Error("change password", "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}
	// Clear the default-password flag the login handler may have set: the new
	// hash is stored, and auth.ValidatePassword above rejects the weak shape
	// ("admin123" has no uppercase or digit), so no future login can verify
	// against the default and re-set it. Without this, the requirePasswordChanged
	// guard would keep bouncing the admin to this page after they already won.
	ws.store.SetMustChangePassword(false)
	slog.Info("Admin password changed")
	// Invalidate session so the admin must re-authenticate with the new password.
	sess := ws.getSession(r)
	sess.Values["admin"] = false
	b, _ := json.Marshal([]FlashMsg{{"success", "Password updated. Please log in again."}})
	sess.Values["flashes"] = string(b)
	// The password row is already updated and cannot be rolled back. A 500 here
	// would tell the admin the change failed when it succeeded, sending them
	// back to a password that no longer works — the worse of the two outcomes.
	//
	// The store is a CookieStore, so a failed save does leave this browser
	// holding admin=true until the cookie expires. That is the same principal
	// who just authenticated to change their own password, so the cost is a
	// skipped re-login, not an escalation.
	_ = saveSession(w, r, sess)
	http.Redirect(w, r, "/", http.StatusFound)
}

// ─────────────────────────────── store.User management ──────────────────────────────

func (ws *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.parseAdminForm(w, r, clientsPage) {
		return
	}
	name := auth.TruncateAt(r.FormValue("name"), ws.cfg.MaxMsgLen)

	if !auth.ValidateName(name) {
		ws.addFlash(w, r, "error", "Client name must be between 1 and 100 characters")
		http.Redirect(w, r, clientsPage, http.StatusFound)
		return
	}

	apiKey := auth.GenerateAPIKey()
	if err := ws.store.CreateUser(name, apiKey, ws.cfg.DefaultRL); err != nil {
		ws.addFlash(w, r, "error", err.Error())
		http.Redirect(w, r, clientsPage, http.StatusFound)
		return
	}

	slog.Info("User registered", "name", name)
	ws.writeAPIKeyPage(w, r, "Registration Successful", name, apiKey)
}

// writeAPIKeyPage shows a freshly issued API key, once, in the body of the
// response that created it.
//
// The key must not travel any other way. A flash would put it in the session
// cookie, which the browser keeps re-sending until the flash is next rendered
// — encrypted, but still a copy stored outside this response; the database
// holds its hash and, for the OpenCode config export, an encrypted copy. No
// caching, for the same reason: this page is the key's only plaintext copy.
// It renders in the shared layout, so flashes queued before the call show on
// this page.
func (ws *Server) writeAPIKeyPage(w http.ResponseWriter, r *http.Request, heading, name, apiKey string) {
	w.Header().Set("Cache-Control", "no-store")
	ws.renderPage(w, "api_key", APIKeyData{
		BaseData: ws.newBaseData(w, r),
		Heading:  heading,
		Name:     name,
		APIKey:   apiKey,
	})
}

func (ws *Server) handleToggle(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	uid := uidFromVars(r)
	user, err := ws.store.UserByID(uid)
	if err != nil || user == nil {
		http.Error(w, "User not found", 404)
		return
	}
	newStatus := "active"
	if user.Status == "active" {
		newStatus = "disabled"
	}
	if err := ws.store.UpdateUserStatus(uid, newStatus); err != nil {
		slog.Error("toggle user", "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}
	slog.Info("User status toggled", "uid", uid, "status", newStatus)
	http.Redirect(w, r, clientsPage, http.StatusFound)
}

// handleSetMCP turns backend MCP tool use on or off for one key. The form
// sends the state it wants (mcp=on|off) instead of asking for a flip, so a
// double submit or a stale tab cannot undo what the admin just chose.
//
// Registered in Server.Routes as /admin/set-mcp/{uid:[0-9]+} (POST).
func (ws *Server) handleSetMCP(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	uid := uidFromVars(r)
	if !ws.parseAdminForm(w, r, clientsPage) {
		return
	}
	user, err := ws.store.UserByID(uid)
	if err != nil || user == nil {
		http.Error(w, "User not found", 404)
		return
	}
	var enabled bool
	switch r.FormValue("mcp") {
	case "on":
		enabled = true
	case "off":
		enabled = false
	default:
		http.Error(w, "mcp must be on or off", http.StatusBadRequest)
		return
	}
	if err := ws.store.SetUserMCP(uid, enabled); err != nil {
		slog.Error("set mcp", "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}
	slog.Info("MCP permission updated", "uid", uid, "enabled", enabled)
	state := "disabled"
	if enabled {
		state = "enabled"
	}
	ws.addFlash(w, r, "success", fmt.Sprintf("MCP tools %s for %s", state, user.Name))
	http.Redirect(w, r, clientsPage, http.StatusFound)
}

// handleAdminResetKey issues a user a new API key. It takes effect at once:
// the old key stops working the moment RotateAPIKey returns.
func (ws *Server) handleAdminResetKey(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	uid := uidFromVars(r)
	user, err := ws.store.UserByID(uid)
	if err != nil || user == nil {
		http.Error(w, "User not found", 404)
		return
	}
	if !ws.parseAdminForm(w, r, clientsPage) {
		return
	}
	newKey, err := ws.store.RotateAPIKey(uid)
	if err != nil {
		slog.Error("rotate api key", "uid", uid, "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}
	slog.Info("API key rotated", "uid", uid)
	ws.writeAPIKeyPage(w, r, "API Key Reset", user.Name, newKey)
}

func (ws *Server) handleUpdateRateLimit(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	uid := uidFromVars(r)
	if !ws.parseAdminForm(w, r, clientsPage) {
		return
	}
	rl, err := strconv.Atoi(r.FormValue("rate_limit"))
	if err != nil || rl < 1 {
		rl = 1
	}
	if rl > 1000 {
		rl = 1000
	}
	if err := ws.store.UpdateUserRateLimit(uid, rl); err != nil {
		slog.Error("update rate limit", "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}
	slog.Info("Rate limit updated", "uid", uid, "limit", rl)
	ws.addFlash(w, r, "success", fmt.Sprintf("Rate limit updated for user %d: %d requests/minute", uid, rl))
	http.Redirect(w, r, clientsPage, http.StatusFound)
}

// handleSetQuota sets a user's daily token quota (0 = unlimited). It mirrors
// handleUpdateRateLimit: the same per-user POST shape, the same
// flash-and-redirect on failure. Where rate limiting bounds speed
// (requests/minute), quota bounds total consumption (tokens/day) — see the
// header comment in internal/store/quota.go for the split between the two.
//
// SetQuota keys the column by user *name* because that is what the request
// path and the usage aggregates key by; the uid in the route exists only so
// the form target matches the other per-user actions.
//
// Registered in Server.Routes as /admin/set-quota/{uid:[0-9]+} (POST).
func (ws *Server) handleSetQuota(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	uid := uidFromVars(r)
	if !ws.parseAdminForm(w, r, clientsPage) {
		return
	}
	user, err := ws.store.UserByID(uid)
	if err != nil || user == nil {
		http.Error(w, "User not found", 404)
		return
	}
	// The input on the page is deliberately blank rather than prefilled with
	// the current quota: DashboardData carries no per-user quota (the store.User
	// struct does not have one, and the store owns that struct), and blank is
	// the honest "unlimited" state. An explicit 0 means the same thing.
	raw := strings.TrimSpace(r.FormValue("quota_tokens"))
	if raw == "" {
		raw = "0"
	}
	quota, err := strconv.Atoi(raw)
	if err != nil || quota < 0 {
		// A negative budget is nonsense (SetQuota rejects it too), and a
		// non-integer one is a typo that clamping would launder into a real
		// budget the admin never meant.
		ws.addFlash(w, r, "error", "Token quota must be a whole number of tokens; 0 means unlimited")
		http.Redirect(w, r, clientsPage, http.StatusFound)
		return
	}
	if err := ws.store.SetQuota(user.Name, quota); err != nil {
		slog.Error("set quota", "uid", uid, "user", user.Name, "err", err)
		ws.addFlash(w, r, "error", "Could not save the token quota — nothing was changed")
		http.Redirect(w, r, clientsPage, http.StatusFound)
		return
	}
	slog.Info("Token quota set", "uid", uid, "user", user.Name, "quota", quota)
	if quota == 0 {
		ws.addFlash(w, r, "success", fmt.Sprintf("Token quota for %s cleared: unlimited.", user.Name))
	} else {
		ws.addFlash(w, r, "success", fmt.Sprintf("Token quota for %s set to %d tokens/day.", user.Name, quota))
	}
	http.Redirect(w, r, clientsPage, http.StatusFound)
}

// ─────────────────────────────── Help ─────────────────────────────────────────

func (ws *Server) handleAdminHelp(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.requirePasswordChanged(w, r) {
		return
	}
	ws.renderPage(w, "help", HelpData{BaseData: ws.newBaseData(w, r), PublicURL: ws.publicBaseURL(r)})
}

// ─────────────────────────────── Logs ─────────────────────────────────────────

func (ws *Server) handleAdminLogs(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.requirePasswordChanged(w, r) {
		return
	}
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	ws.renderPage(w, "logs", LogsData{
		BaseData: ws.newBaseData(w, r),
		Search:   search,
	})
}

func (ws *Server) handleAdminLogsData(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, 401, map[string]string{"error": "Unauthorized"})
		return
	}
	const pageSize = 10
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	page := maxInt(1, queryInt(r, "page", 1))

	total, err := ws.store.RequestLogsCount(search)
	if err != nil {
		slog.Error("getRequestLogsCount", "err", err)
		httpx.JSON(w, 500, map[string]string{"error": "Internal server error"})
		return
	}

	pages := maxInt(1, (total+pageSize-1)/pageSize)
	page = minInt(page, pages)
	offset := (page - 1) * pageSize

	slice, err := ws.store.RequestLogsPage(search, pageSize, offset)
	if err != nil {
		slog.Error("getRequestLogsPage", "err", err)
		httpx.JSON(w, 500, map[string]string{"error": "Internal server error"})
		return
	}

	httpx.JSON(w, 200, map[string]interface{}{
		"logs":   slice,
		"count":  len(slice),
		"total":  total,
		"page":   page,
		"pages":  pages,
		"search": search,
	})
}

func (ws *Server) handleAdminSystemLogs(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, 401, map[string]string{"error": "Unauthorized"})
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	page := maxInt(1, queryInt(r, "page", 1))

	entries := ws.logs.Entries()
	// Reverse (newest first)
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	if q != "" {
		var filtered []logging.Entry
		for _, e := range entries {
			if strings.Contains(strings.ToLower(e.Msg), q) {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}

	total := len(entries)
	pages := maxInt(1, (total+9)/10)
	page = minInt(page, pages)
	start := (page - 1) * 10
	end := minInt(start+10, total)
	var slice []logging.Entry
	if start < total {
		slice = entries[start:end]
	}

	httpx.JSON(w, 200, map[string]interface{}{
		"logs":   slice,
		"count":  len(slice),
		"total":  total,
		"page":   page,
		"pages":  pages,
		"search": q,
	})
}

func (ws *Server) handleAdminSystemLogsExport(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	entries := ws.logs.Entries()
	// Reverse
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	if q != "" {
		var filtered []logging.Entry
		for _, e := range entries {
			if strings.Contains(strings.ToLower(e.Msg), q) {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", "attachment; filename=system_logs.csv")
	w.Header().Set("Cache-Control", "no-store")

	cw := csv.NewWriter(w)
	cw.Write([]string{"timestamp", "level", "logger", "message"})
	for _, e := range entries {
		cw.Write([]string{e.TS, e.Level, e.Name, e.Msg})
	}
	cw.Flush()
}

func (ws *Server) handleAdminSystemLogsReset(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, 401, map[string]string{"error": "Unauthorized"})
		return
	}
	ws.logs.Clear()
	slog.Info("System log buffer cleared by admin")
	httpx.JSON(w, 200, map[string]bool{"ok": true})
}

// ─────────────────────────────── CSV Export ───────────────────────────────────

func (ws *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	uid := uidFromVars(r)
	rows, err := ws.store.UserLogs(uid)
	if err != nil {
		slog.Error("getUserLogs", "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}

	// Mark the user as exported in the session, which handleDelete requires.
	// This must happen before the first byte of the CSV: the session lives in
	// a cookie, and headers (Set-Cookie included) are sent with the first
	// write, so a save after the body is silently dropped and the delete is
	// refused forever. A failed save is logged by saveSession and only means
	// the delete will ask for the export again.
	sess := ws.getSession(r)
	sess.Values[fmt.Sprintf("exported_%d", uid)] = true
	_ = saveSession(w, r, sess)

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=user_%d_audit.csv", uid))
	w.Header().Set("Cache-Control", "no-store")

	cw := csv.NewWriter(w)
	cw.Write([]string{"log_id", "prompt", "response", "timestamp"})
	for _, row := range rows {
		cw.Write([]string{strconv.Itoa(row.ID), row.Prompt, row.Response, row.TS})
	}
	cw.Flush()
	slog.Info("CSV export", "uid", uid)
}

func (ws *Server) handleExportAllLogs(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	it, err := ws.store.RequestLogRows(r.Context())
	if err != nil {
		slog.Error("request_logs export", "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}
	defer it.Close()

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", "attachment; filename=request_logs.csv")
	w.Header().Set("Cache-Control", "no-store")

	cw := csv.NewWriter(w)
	cw.Write([]string{"id", "timestamp", "method", "path", "client_ip", "client_name", "status_code",
		"request_id", "model_requested", "model_served", "engine_name", "engine_type",
		"streamed", "ttft_ms", "duration_ms", "in_tokens", "out_tokens",
		"stop_reason", "outcome", "upstream_error", "user_agent"})
	// The 200 and the header row are already on the wire, so there is no
	// error status left to send. The walk stops at the first bad row: a
	// truncated prefix is recoverable by the operator, a silently skipped row
	// in the middle of an audit export is not.
	for it.Next() {
		row := it.Row()
		cw.Write([]string{
			strconv.Itoa(row.ID), row.TS, row.Method, row.Path,
			row.ClientIP, row.UserName, strconv.Itoa(row.StatusCode),
			row.RequestID, row.ModelRequested, row.ModelServed, row.EngineName, row.EngineType,
			strconv.Itoa(row.Streamed), strconv.Itoa(row.TTFTMs), strconv.Itoa(row.DurationMs),
			strconv.Itoa(row.InTokens), strconv.Itoa(row.OutTokens),
			row.StopReason, row.Outcome, row.UpstreamError, row.UserAgent,
		})
	}
	cw.Flush()
	if err := it.Err(); err != nil {
		slog.Error("request_logs export iteration", "err", err)
	}
	slog.Info("CSV export request logs")
}

// ─────────────────────────────── Delete user ──────────────────────────────────

func (ws *Server) handleConfirmDelete(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	uid := uidFromVars(r)
	ws.renderPage(w, "confirm_delete", ConfirmDeleteData{
		BaseData: ws.newBaseData(w, r),
		UID:      uid,
	})
}

func (ws *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	uid := uidFromVars(r)
	sess := ws.getSession(r)

	exported, _ := sess.Values[fmt.Sprintf("exported_%d", uid)].(bool)
	if !exported {
		http.Error(w, "Export required before delete", http.StatusForbidden)
		return
	}

	if err := ws.store.DeleteUser(uid); err != nil {
		slog.Error("deleteUser", "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}
	delete(sess.Values, fmt.Sprintf("exported_%d", uid))
	// The user row is already gone; the stale exported_ flag is cosmetic.
	_ = saveSession(w, r, sess)
	slog.Info("User deleted", "uid", uid)
	http.Redirect(w, r, clientsPage, http.StatusFound)
}

// ─────────────────────────────── Reset system ─────────────────────────────────

func (ws *Server) handleResetSystem(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if err := ws.store.ResetSystem(); err != nil {
		slog.Error("resetSystem", "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}
	slog.Info("System reset: all logs and rate-limit entries cleared")
	ws.addFlash(w, r, "success", "System reset: all logs and rate-limit entries have been cleared.")
	// The reset already happened. This parse only feeds the redirect-target
	// read below, which is guarded by an allow-list, so a malformed body
	// falls through to the default target — the safe answer either way.
	_ = r.ParseForm()
	// Allow-list, not a free-form path: "next" is attacker-controllable, and
	// echoing it into a redirect unchecked is an open-redirect.
	dest := "/admin/panel"
	switch r.FormValue("next") {
	case "admin_logs":
		dest = "/admin/logs"
	case "settings_page":
		dest = "/admin/settings-page"
	}
	http.Redirect(w, r, dest, http.StatusFound)
}

// ─────────────────────────────── Clients page ─────────────────────────────────

// clientsPage lists the registered clients and registers new ones; every
// client action that redirects comes back here.
const clientsPage = "/admin/clients"

func (ws *Server) handleAdminClients(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.requirePasswordChanged(w, r) {
		return
	}
	users, err := ws.store.AllUsers()
	if err != nil {
		slog.Error("getAllUsers", "err", err)
		http.Error(w, "Internal server error", 500)
		return
	}
	ws.renderPage(w, "clients", ClientsData{
		BaseData:      ws.newBaseData(w, r),
		Users:         users,
		ConnectURLs:   ws.connectURLs(),
		PublicBaseURL: ws.publicBaseURL(r),
	})
}

// ─────────────────────────────── Users redirect ───────────────────────────────

func (ws *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	http.Redirect(w, r, clientsPage, http.StatusFound)
}

// ─────────────────────────────── Helpers ──────────────────────────────────────

// parseAdminForm parses a browser form post, reporting failure the way every
// other validation failure in these handlers does: a flash plus a redirect back
// to the page that submitted it. Returns false when the caller should stop.
//
// The alternative — ignoring the error — is worse than it looks: a malformed
// body does not stop the handler, it reaches it as silently-empty form values.
// handleUpdateRateLimit, for one, would then read "" as the limit, fail the
// Atoi, and clamp the user to 1 request per window without saying why.
func (ws *Server) parseAdminForm(w http.ResponseWriter, r *http.Request, back string) bool {
	if err := r.ParseForm(); err != nil {
		slog.Warn("malformed form submission", "path", r.URL.Path, "err", err)
		ws.addFlash(w, r, "error", "Could not read the submitted form. Please try again.")
		http.Redirect(w, r, back, http.StatusFound)
		return false
	}
	return true
}

// saveSession persists a session and reports whether it stuck.
//
// The store writes through Set-Cookie, so a failure means the browser keeps the
// cookie it already had. Callers that are about to *announce* a state change —
// logged in, logged out — must not redirect on false: the redirect would assert
// a session the client never received. Callers whose change has already landed
// elsewhere (a password row, a deleted user) should carry on; the log line is
// the whole remedy available to them.
func saveSession(w http.ResponseWriter, r *http.Request, sess *sessions.Session) bool {
	if err := sess.Save(r, w); err != nil {
		slog.Error("session save failed", "path", r.URL.Path, "err", err)
		return false
	}
	return true
}

func uidFromVars(r *http.Request) int {
	vars := mux.Vars(r)
	uid, _ := strconv.Atoi(vars["uid"])
	return uid
}

func queryInt(r *http.Request, key string, def int) int {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def
	}
	i, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return i
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// handleSetQuota is registered in Server.Routes as
// /admin/set-quota/{uid:[0-9]+} (POST), alongside the other per-user actions.

package web

import (
	"fmt"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gateway42/internal/alert"
)

// helpBody renders the Help page as the admin at url sees it.
func helpBody(t *testing.T, url string) string {
	t.Helper()
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	rec := httptest.NewRecorder()
	testServer().handleAdminHelp(rec, adminGet(t, url))
	return rec.Body.String()
}

// The Help page hands admins the URL to give clients, so it has to be the one
// this gateway answers on: after setup-https.sh, http://…:4200 no longer does.
func TestHelpPageShowsTheAddressInUse(t *testing.T) {
	body := helpBody(t, "https://gateway-mac.local:8443/admin/help")
	for _, want := range []string{
		"<pre>https://gateway-mac.local:8443/v1</pre>",
		"curl https://gateway-mac.local:8443/v1/chat/completions",
		`base_url="https://gateway-mac.local:8443/v1"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("help page missing %q", want)
		}
	}
	if strings.Contains(body, ":4200") {
		t.Error("help page still names port 4200")
	}
}

func pct(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) + "%" }

// The Help page names each alert's default limit as the code has it, so an
// admin who reads it is not told a limit the monitor does not use.
func TestHelpNamesTheAlertDefaults(t *testing.T) {
	d := alert.Defaults()
	sec := between(helpBody(t, "/admin/help"), `id="help-alerts"`, `<!-- Logs -->`)
	if sec == "" {
		t.Fatal("no System and alerts section on the Help page")
	}
	want := []string{
		fmt.Sprintf("%d checks in a row", d.DownAfter),
		fmt.Sprintf("%d checks", d.StallAfter),
		pct(d.MemWarnPct) + " used", "critical at " + pct(d.MemCritPct),
		pct(d.DiskWarnPct) + " full",
		pct(d.QuotaWarnPct) + " of its daily",
		"by default",
	}
	if d.EngineCritAfterHours == 0 {
		want = append(want, "never critical")
	}
	for _, w := range want {
		if !strings.Contains(sec, w) {
			t.Errorf("System and alerts does not say %q", w)
		}
	}
}

// Every in-page link on the Help page lands on a section that exists.
func TestHelpLinksResolve(t *testing.T) {
	body := helpBody(t, "/admin/help")
	links := regexp.MustCompile(`href="#([A-Za-z0-9_-]+)"`).FindAllStringSubmatch(body, -1)
	if len(links) == 0 {
		t.Fatal("no in-page links found; the page did not render")
	}
	for _, l := range links {
		if !strings.Contains(body, `id="`+l[1]+`"`) {
			t.Errorf("link #%s has no section with that id", l[1])
		}
	}
}

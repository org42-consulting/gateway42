package web

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The Help page hands admins the URL to give clients, so it has to be the one
// this gateway answers on: after setup-https.sh, http://…:7000 no longer does.
func TestHelpPageShowsTheAddressInUse(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	rec := httptest.NewRecorder()
	req := adminGet(t, "https://gateway-mac.local:8443/admin/help")
	testServer().handleAdminHelp(rec, req)

	body := rec.Body.String()
	for _, want := range []string{
		"<pre>https://gateway-mac.local:8443/v1</pre>",
		"curl https://gateway-mac.local:8443/v1/chat/completions",
		`base_url="https://gateway-mac.local:8443/v1"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("help page missing %q", want)
		}
	}
	if strings.Contains(body, ":7000") {
		t.Error("help page still names port 7000")
	}
}

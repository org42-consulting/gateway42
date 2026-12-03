package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Deleting a client requires exporting its data first: the export sets a
// flag in the admin's session, and the delete checks it. The flag travels in
// the session cookie, so the export response must carry that cookie.
func TestDeleteAfterExport(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	if err := st.CreateUser("doomed", "sk-gw-doomed", 10); err != nil {
		t.Fatal(err)
	}
	u, _ := st.UserByAPIKey("sk-gw-doomed")
	if u == nil {
		t.Fatal("user not created")
	}
	uid := "1"
	session := map[interface{}]interface{}{"admin": true, csrfSessionKey: testCSRF}

	deleteWith := func(cookies []*http.Cookie) *httptest.ResponseRecorder {
		form := url.Values{"_csrf": {testCSRF}}
		r := httptest.NewRequest(http.MethodPost, "/delete/"+uid, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		setupRouter().ServeHTTP(rec, r)
		return rec
	}

	// Without an export, the delete is refused.
	seed := requestWithSession(t, http.MethodGet, "/", session)
	if rec := deleteWith(seed.Cookies()); rec.Code != http.StatusForbidden {
		t.Fatalf("delete without export: %d, want 403", rec.Code)
	}

	// Export, then delete with the cookies the export handed back.
	exp := requestWithSession(t, http.MethodGet, "/export/"+uid, session)
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, exp)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "log_id,") {
		t.Fatalf("export: %d %.100s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("the export response sets no session cookie, so the exported flag never reaches the browser")
	}
	if rec := deleteWith(cookies); rec.Code != http.StatusFound {
		t.Fatalf("delete after export: %d %s", rec.Code, rec.Body.String())
	}
	if u, _ := st.UserByID(1); u != nil {
		t.Error("the user still exists after the delete")
	}
}

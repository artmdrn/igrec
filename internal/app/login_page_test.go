package app

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func formAction(t *testing.T, h http.Header) string {
	t.Helper()
	for _, directive := range strings.Split(h.Get("Content-Security-Policy"), ";") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(directive), "form-action "); ok {
			return value
		}
	}
	t.Fatalf("no form-action in %q", h.Get("Content-Security-Policy"))
	return ""
}

func TestLoginPageAllowsRedirectToChosenServer(t *testing.T) {
	a := testApp(t)
	handler := New(a.cfg, a.db)
	for path, want := range map[string]string{
		"/login":                       "'self' https:",
		"/auth/magic?token=bad":        "'self' https:",
		"/auth/mastodon/callback?code": "'self' https:",
		"/join":                        "'self'",
		"/":                            "'self'",
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if got := formAction(t, w.Header()); got != want {
			t.Errorf("%s: form-action %q, want %q", path, got, want)
		}
	}
}

func TestLoginErrorPagesHaveWorkingForms(t *testing.T) {
	a := testApp(t)
	tokenField := regexp.MustCompile(`name="csrf_token" value="([^"]*)"`)
	for name, handler := range map[string]http.HandlerFunc{
		"/auth/magic?token=bad":    a.magic,
		"/auth/mastodon/callback":  a.mastodonCallback,
		"/auth/indieauth/callback": a.indieAuthCallback,
	} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodGet, name, nil))
		cookie := cookieByName(w.Result(), csrfCookie)
		fields := tokenField.FindAllStringSubmatch(w.Body.String(), -1)
		if cookie == nil || len(fields) != 3 {
			t.Errorf("%s: cookie %v, %d token fields, want 3", name, cookie, len(fields))
			continue
		}
		for _, field := range fields {
			if field[1] != cookie.Value {
				t.Errorf("%s: form token %q does not match the cookie", name, field[1])
			}
		}
	}
}

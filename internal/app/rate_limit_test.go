package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRateLimiterAllowsWithinLimit(t *testing.T) {
	limiter := &rateLimiter{buckets: map[string]rateBucket{}}
	if !limiter.allow("k", 2, time.Minute) {
		t.Fatal("first request should pass")
	}
	if !limiter.allow("k", 2, time.Minute) {
		t.Fatal("second request should pass")
	}
	if limiter.allow("k", 2, time.Minute) {
		t.Fatal("third request should be limited")
	}
}

func TestClientKeyPrefersCloudflareHeader(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("CF-Connecting-IP", "203.0.113.8")
	if got := clientKey(req); got != "203.0.113.8" {
		t.Fatalf("clientKey = %q", got)
	}
}

func TestLoginPostRateLimitsAuthByIP(t *testing.T) {
	a := testApp(t)
	csrf := "csrf-token"
	for i := 0; i < 30; i++ {
		form := url.Values{}
		form.Set(csrfField, csrf)
		form.Set("email", "missing"+time.Duration(i).String()+"@example.com")
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: csrfCookie, Value: csrf})
		req.RemoteAddr = "203.0.113.10:1234"
		w := httptest.NewRecorder()
		a.login(w, req)
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("request %d was limited too early", i+1)
		}
	}

	form := url.Values{}
	form.Set(csrfField, csrf)
	form.Set("email", "missing-final@example.com")
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: csrf})
	req.RemoteAddr = "203.0.113.10:1234"
	w := httptest.NewRecorder()
	a.login(w, req)

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected status %d, got %d", http.StatusTooManyRequests, w.Code)
	}
}

func TestIndieAuthStartRateLimitsBeforeDiscovery(t *testing.T) {
	a := testApp(t)
	csrf := "csrf-token"
	for i := 0; i < 20; i++ {
		form := url.Values{}
		form.Set(csrfField, csrf)
		form.Set("me", "")
		req := httptest.NewRequest(http.MethodPost, "/auth/indieauth/start", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: csrfCookie, Value: csrf})
		req.RemoteAddr = "203.0.113.20:1234"
		w := httptest.NewRecorder()
		a.indieAuthStart(w, req)
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("request %d was limited too early", i+1)
		}
	}

	form := url.Values{}
	form.Set(csrfField, csrf)
	form.Set("me", "")
	req := httptest.NewRequest(http.MethodPost, "/auth/indieauth/start", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: csrf})
	req.RemoteAddr = "203.0.113.20:1234"
	w := httptest.NewRecorder()
	a.indieAuthStart(w, req)

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected status %d, got %d", http.StatusTooManyRequests, w.Code)
	}
}

func TestPasskeyLoginOptionsRateLimitsByIP(t *testing.T) {
	a := testApp(t)
	for i := 0; i < 30; i++ {
		req := httptest.NewRequest(http.MethodPost, "/auth/passkeys/login/options", nil)
		req.RemoteAddr = "203.0.113.30:1234"
		w := httptest.NewRecorder()
		a.passkeyLoginOptions(w, req)
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("request %d was limited too early", i+1)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/auth/passkeys/login/options", nil)
	req.RemoteAddr = "203.0.113.30:1234"
	w := httptest.NewRecorder()
	a.passkeyLoginOptions(w, req)

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected status %d, got %d", http.StatusTooManyRequests, w.Code)
	}
}

func TestRateLimiterStaysSmall(t *testing.T) {
	limiter := &rateLimiter{buckets: make(map[string]rateBucket)}
	long := strings.Repeat("x", 1<<20)
	if !limiter.allow(long, 1, time.Hour) || limiter.allow(long, 1, time.Hour) {
		t.Fatal("a long key must be limited like any other")
	}
	for key := range limiter.buckets {
		if len(key) > 128 {
			t.Fatalf("stored a key of %d bytes", len(key))
		}
	}

	limiter = &rateLimiter{buckets: make(map[string]rateBucket)}
	for i := range 100 {
		limiter.allow(strconv.Itoa(i), 1, time.Nanosecond)
	}
	limiter.sweptAt = time.Now().Add(-2 * time.Minute)
	limiter.allow("next", 1, time.Hour)
	if len(limiter.buckets) != 1 {
		t.Fatalf("%d buckets left after the sweep, want 1", len(limiter.buckets))
	}
}

type countingReader struct{ read int64 }

func (c *countingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	c.read += int64(len(p))
	return len(p), nil
}

func TestPublicFormsDoNotReadHugeBodies(t *testing.T) {
	a := testApp(t)
	handler := New(a.cfg, a.db)
	for _, path := range []string{"/login", "/join", "/auth/mastodon/start", "/auth/passkeys/login", "/write"} {
		for _, contentType := range []string{"application/x-www-form-urlencoded", "multipart/form-data; boundary=b"} {
			body := &countingReader{}
			req := httptest.NewRequest(http.MethodPost, path, io.LimitReader(body, 64<<20))
			req.Header.Set("Content-Type", contentType)
			req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "token"})
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if body.read > 2<<20 {
				t.Errorf("%s (%s): read %d bytes", path, contentType, body.read)
			}
			if w.Code < 300 {
				t.Errorf("%s (%s): status %d", path, contentType, w.Code)
			}
		}
	}
}

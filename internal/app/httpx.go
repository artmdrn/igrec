package app

import (
	"errors"
	"log"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]rateBucket
	sweptAt time.Time
}

type rateBucket struct {
	ResetAt time.Time
	Count   int
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (a *App) withRequestLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if panicValue := recover(); panicValue != nil {
				log.Printf("panic method=%s path=%s remote=%s err=%v", r.Method, r.URL.Path, r.RemoteAddr, panicValue)
				http.Error(rec, "internal server error", http.StatusInternalServerError)
			}
			log.Printf("request method=%s path=%s status=%d duration_ms=%d remote=%s", r.Method, r.URL.Path, rec.status, time.Since(started).Milliseconds(), r.RemoteAddr)
		}()
		next.ServeHTTP(rec, r)
	})
}

// limitBody bounds what a handler can read. It runs first because checking the
// CSRF token already parses the whole form, whoever sent it.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := int64(1 << 20)
		switch {
		case r.URL.Path == "/write", strings.HasPrefix(r.URL.Path, "/api/"):
			limit = maxUploadBytes + 2<<20
		case r.URL.Path == "/inbound/email": // images arrive base64-encoded
			limit = 2 * maxUploadBytes
		}
		if r.ContentLength > limit {
			http.Error(w, "request is too large", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

const contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		next.ServeHTTP(w, r)
	})
}

func (a *App) healthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := a.db.Ping(); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

func (a *App) render(w http.ResponseWriter, r *http.Request, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if page, ok := data.(map[string]any); ok {
		if user, authenticated := a.currentUser(r); authenticated {
			page["CurrentUser"] = user
		}
	}
	if err := a.templates.ExecuteTemplate(w, name, data); err != nil && !errors.Is(err, http.ErrHandlerTimeout) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// renderLogin renders the login page, always with working forms. Browsers apply
// form-action to redirects after a submit too, and the Mastodon and IndieAuth
// forms redirect to the server the person named, so this page allows https.
func (a *App) renderLogin(w http.ResponseWriter, r *http.Request, data map[string]any) {
	w.Header().Set("Content-Security-Policy", contentSecurityPolicy+" https:")
	a.render(w, r, "login.html", a.withCSRF(w, r, data))
}

func (a *App) allowRate(key string, limit int, window time.Duration) bool {
	if a.limiter == nil {
		return true
	}
	return a.limiter.allow(key, limit, window)
}

func (l *rateLimiter) allow(key string, limit int, window time.Duration) bool {
	if limit <= 0 || window <= 0 {
		return true
	}
	// Keys can contain what a client sent, such as an email address.
	if len(key) > 128 {
		key = hashToken(key)
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.sweptAt) > time.Minute {
		l.sweptAt = now
		for key, bucket := range l.buckets {
			if !bucket.ResetAt.After(now) {
				delete(l.buckets, key)
			}
		}
	}
	bucket := l.buckets[key]
	if !bucket.ResetAt.After(now) {
		bucket = rateBucket{ResetAt: now.Add(window)}
	}
	if bucket.Count >= limit {
		l.buckets[key] = bucket
		return false
	}
	bucket.Count++
	l.buckets[key] = bucket
	return true
}

// clientKey names the visitor for rate limits. The headers with the visitor's
// address count only when they come from a proxy on this machine or its
// network; anyone else could write a new one for every request.
func clientKey(r *http.Request) string {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return "unknown"
	}
	addr := peer.Addr().Unmap()
	if addr.IsLoopback() || addr.IsPrivate() {
		for _, header := range []string{"CF-Connecting-IP", "X-Real-IP"} {
			if visitor, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get(header))); err == nil {
				addr = visitor.Unmap()
				break
			}
		}
	}
	if addr.Is6() {
		// One IPv6 visitor has at least a /64 to pick addresses from.
		return netip.PrefixFrom(addr.WithZone(""), 64).Masked().String()
	}
	return addr.String()
}

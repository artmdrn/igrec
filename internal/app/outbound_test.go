package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

func TestPublicAddress(t *testing.T) {
	for raw, want := range map[string]bool{
		"1.1.1.1":                true,
		"140.82.112.3":           true,
		"2606:4700:4700::1111":   true,
		"0.0.0.0":                false,
		"0.1.2.3":                false,
		"10.0.0.5":               false,
		"100.64.0.1":             false,
		"127.0.0.1":              false,
		"127.9.9.9":              false,
		"169.254.169.254":        false,
		"172.16.0.1":             false,
		"192.0.0.192":            false,
		"192.168.1.1":            false,
		"198.18.0.1":             false,
		"224.0.0.1":              false,
		"240.0.0.1":              false,
		"255.255.255.255":        false,
		"::":                     false,
		"::1":                    false,
		"::ffff:127.0.0.1":       false,
		"::ffff:169.254.169.254": false,
		"64:ff9b::7f00:1":        false,
		"2002:7f00:1::":          false,
		"fc00::1":                false,
		"fe80::1":                false,
		"ff02::1":                false,
	} {
		if got := publicAddress(netip.MustParseAddr(raw)); got != want {
			t.Errorf("publicAddress(%s) = %v, want %v", raw, got, want)
		}
	}
}

func TestOutboundClientRefusesPrivateAddresses(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer server.Close()

	for _, target := range []string{server.URL, strings.Replace(server.URL, "127.0.0.1", "localhost", 1)} {
		resp, err := NewOutboundClient().Get(target)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("expected %s to be refused", target)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("private server was reached %d times", hits.Load())
	}
}

// onlyServer lets a test client reach one httptest server and keeps the
// production check for every other address.
func onlyServer(server *httptest.Server) func(string, string, syscall.RawConn) error {
	allowed := server.Listener.Addr().String()
	return func(network, address string, conn syscall.RawConn) error {
		if address == allowed {
			return nil
		}
		return refusePrivateAddress(network, address, conn)
	}
}

func TestOutboundClientChecksEveryRedirectHop(t *testing.T) {
	var hits atomic.Int32
	private := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer private.Close()

	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		public := httptest.NewServer(http.RedirectHandler(private.URL, status))
		resp, err := newOutboundClient(onlyServer(public)).Post(public.URL, "text/plain", strings.NewReader("x"))
		if err == nil {
			resp.Body.Close()
			t.Errorf("expected %d redirect to a private address to fail", status)
		}
		public.Close()
	}
	if hits.Load() != 0 {
		t.Fatalf("private server was reached %d times", hits.Load())
	}
}

func TestOutboundClientLimitsRedirectsAndBody(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/loop" {
			hits.Add(1)
			http.Redirect(w, r, "/loop", http.StatusFound)
			return
		}
		_, _ = w.Write(make([]byte, outboundMaxBody+1))
	}))
	defer server.Close()
	client := newOutboundClient(onlyServer(server))

	if resp, err := client.Get(server.URL + "/loop"); err == nil {
		resp.Body.Close()
		t.Error("expected redirect loop to fail")
	}
	if got := hits.Load(); got != outboundMaxRedirects+1 {
		t.Errorf("expected %d requests, got %d", outboundMaxRedirects+1, got)
	}

	resp, err := client.Get(server.URL + "/big")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if n, err := io.Copy(io.Discard, resp.Body); err == nil || n > outboundMaxBody {
		t.Errorf("expected body to be cut at %d bytes, read %d, err=%v", outboundMaxBody, n, err)
	}
}

func TestOutboundClientRefusesDowngradeToHTTP(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("plain http server was reached")
	}))
	defer plain.Close()
	secure := httptest.NewTLSServer(http.RedirectHandler(plain.URL, http.StatusFound))
	defer secure.Close()

	client := newOutboundClient(func(string, string, syscall.RawConn) error { return nil })
	client.Transport.(cappedTransport).base.(*http.Transport).TLSClientConfig = secure.Client().Transport.(*http.Transport).TLSClientConfig
	if resp, err := client.Get(secure.URL); err == nil {
		resp.Body.Close()
		t.Error("expected https to http redirect to fail")
	}
}

func TestPushDeliveryCannotReachPrivateAddress(t *testing.T) {
	a := testApp(t)
	pair := mustVAPIDPair(t)
	a.cfg.VAPIDPublic, a.cfg.VAPIDPrivate = pair.public, pair.private
	user, err := a.db.CreateUser("member", "member@example.com")
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer server.Close()

	const p256dh = "BNNL5ZaTfK81qhXOx23-wewhigUeFb632jN6LvRWCFH1ubQr77FE_9qV1FuojuRmHP42zmf34rXgW80OvUVDgTk"
	const auth = "zqbxT6JKstKSY9JKibZLSQ"
	if err := a.db.UpsertPushSubscription(user.ID, server.URL, p256dh, auth); err != nil {
		t.Fatal(err)
	}
	err = a.sendPushToUser(user.ID, pushMessage{Title: "igrec", Tag: "t"})
	if err == nil || !strings.Contains(err.Error(), "non-public address") {
		t.Fatalf("expected refused dial, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("private server was reached %d times", hits.Load())
	}
}

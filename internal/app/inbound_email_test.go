package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"igrec.net/igrec/internal/store"
)

func TestFirstInboundWordAcceptsStandaloneWordLine(t *testing.T) {
	got, err := firstInboundWord("hi:\n\nember\n\n> prior thread")
	if err != nil {
		t.Fatal(err)
	}
	if got != "ember" {
		t.Fatalf("expected ember, got %q", got)
	}
}

func TestFirstInboundWordRejectsSentenceLine(t *testing.T) {
	if _, err := firstInboundWord("today is ember"); err == nil {
		t.Fatal("expected sentence line to be rejected")
	}
}

func TestInboundEmailRejectsSentenceBody(t *testing.T) {
	a := testApp(t)
	a.cfg.AppSecret = "test-secret"
	if _, err := a.db.CreateUser("cc00ffee", "cc@example.com"); err != nil {
		t.Fatal(err)
	}

	body, err := json.Marshal(map[string]any{
		"from":          "cc@example.com",
		"from_verified": true,
		"to":            "_+cc00ffee@igrec.net",
		"text":          "today is ember",
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/inbound/email", bytes.NewReader(body))
	req.Header.Set("X-Igrec-Secret", "test-secret")
	w := httptest.NewRecorder()

	a.inboundEmail(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected status %d, got %d: %s", http.StatusBadRequest, w.Code, w.Body.String())
	}
	posts, err := a.db.PostsByUser("cc00ffee", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 0 {
		t.Fatalf("expected no posts, got %#v", posts)
	}
}

func postInboundEmail(t *testing.T, a *App, from string, verified bool, to string) int {
	t.Helper()
	body, err := json.Marshal(map[string]any{"from": from, "from_verified": verified, "to": to, "text": "ember"})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/inbound/email", bytes.NewReader(body))
	req.Header.Set("X-Igrec-Secret", a.cfg.AppSecret)
	w := httptest.NewRecorder()
	a.inboundEmail(w, req)
	return w.Code
}

func TestInboundEmailAuthorisation(t *testing.T) {
	a := testApp(t)
	a.cfg.AppSecret = "test-secret"
	alice, err := a.db.CreateUser("Alice", "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := a.db.CreateUser("bob", "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	signed := ReplyAddress(a.cfg, alice)
	_, aliceSignature, _ := strings.Cut(signed, ".")
	otherSecret := a.cfg
	otherSecret.AppSecret = "other-secret"

	if _, err := a.db.EnsureLocalUser("noemail"); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name, from string
		verified   bool
		to         string
		want       int
	}{
		{"signed tag, rewritten sender", "bounce+1@relay.example", false, signed, http.StatusOK},
		{"signed tag, upper-cased", "bounce+1@relay.example", false, "Y <" + strings.ToUpper(signed) + ">", http.StatusOK},
		{"old unsigned tag, own address", "Alice <ALICE@example.com>", true, "_+alice@igrec.net", http.StatusOK},
		{"plain address, own address", "alice@example.com", true, "_@igrec.net", http.StatusOK},
		{"plain address, forged own address", "alice@example.com", false, "_@igrec.net", http.StatusNotFound},
		{"old unsigned tag, forged own address", "alice@example.com", false, "_+Alice@igrec.net", http.StatusNotFound},
		{"old unsigned tag, stranger", "stranger@example.com", true, "_+Alice@igrec.net", http.StatusNotFound},
		{"unsigned id, stranger", "stranger@example.com", true, fmt.Sprintf("_+%d@igrec.net", alice.ID), http.StatusNotFound},
		{"signature of another user", "stranger@example.com", true, fmt.Sprintf("_+%d.%s", bob.ID, aliceSignature), http.StatusNotFound},
		{"signature with another secret", "stranger@example.com", true, ReplyAddress(otherSecret, alice), http.StatusNotFound},
		{"empty signature", "stranger@example.com", true, fmt.Sprintf("_+%d.@igrec.net", alice.ID), http.StatusNotFound},
		{"no sender, account without email", "", true, "_@igrec.net", http.StatusNotFound},
	} {
		if got := postInboundEmail(t, a, test.from, test.verified, test.to); got != test.want {
			t.Errorf("%s: status %d, want %d", test.name, got, test.want)
		}
	}
	if local, _, _ := strings.Cut(ReplyAddress(a.cfg, store.User{ID: math.MaxInt64}), "@"); len(local) > 64 {
		t.Errorf("local part %q is longer than 64 characters", local)
	}

	if err := a.db.SuspendUser(alice.ID); err != nil {
		t.Fatal(err)
	}
	if got := postInboundEmail(t, a, "bounce+1@relay.example", false, signed); got != http.StatusNotFound {
		t.Errorf("suspended user, signed tag: status %d, want %d", got, http.StatusNotFound)
	}
	if got := postInboundEmail(t, a, "alice@example.com", true, "_@igrec.net"); got != http.StatusNotFound {
		t.Errorf("suspended user, own address: status %d, want %d", got, http.StatusNotFound)
	}
}

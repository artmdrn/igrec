package app

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const memberActor = "http://localhost:8080/ap/users/member"

// remoteTestActor is an account on another server with its own signing key.
type remoteTestActor struct {
	id       string
	key      *rsa.PrivateKey
	document map[string]any
	status   int
}

func newRemoteActor(t *testing.T, id string) *remoteTestActor {
	t.Helper()
	actor := &remoteTestActor{id: id, status: http.StatusOK, document: map[string]any{
		"id":    id,
		"type":  "Person",
		"inbox": id[:strings.Index(id, "/users/")] + "/inbox",
	}}
	actor.rotateKey(t)
	return actor
}

func (actor *remoteTestActor) rotateKey(t *testing.T) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	actor.key = key
	actor.document["publicKey"] = map[string]any{
		"id":           actor.id + "#main-key",
		"owner":        actor.id,
		"publicKeyPem": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
	}
}

func unsignedInboxRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, memberActor+"/inbox", strings.NewReader(body))
	req.RequestURI = req.URL.RequestURI()
	sum := sha256.Sum256([]byte(body))
	req.Header.Set("Content-Type", "application/activity+json")
	req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	req.Header.Set("Digest", "SHA-256="+base64.StdEncoding.EncodeToString(sum[:]))
	return req
}

// sign returns an inbox request signed like the app signs its own deliveries.
func (actor *remoteTestActor) sign(t *testing.T, body string) *http.Request {
	t.Helper()
	req := unsignedInboxRequest(body)
	if err := signActivityPubRequest(req, actor.key, actor.id+"#main-key"); err != nil {
		t.Fatal(err)
	}
	return req
}

// signHeaders signs an explicit list of headers, independently of the app.
func (actor *remoteTestActor) signHeaders(t *testing.T, req *http.Request, algorithm string, names ...string) {
	t.Helper()
	lines := make([]string, 0, len(names))
	for _, name := range names {
		switch name {
		case "(request-target)":
			lines = append(lines, name+": post "+req.URL.Path)
		case "host":
			lines = append(lines, name+": "+req.Host)
		default:
			lines = append(lines, name+": "+req.Header.Get(name))
		}
	}
	digest := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	signature, err := rsa.SignPKCS1v15(rand.Reader, actor.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Signature", `keyId="`+actor.id+`#main-key",`+algorithm+`headers="`+strings.Join(names, " ")+`",signature="`+base64.StdEncoding.EncodeToString(signature)+`"`)
}

// remoteActors serves actor documents and accepts every delivery.
func remoteActors(actors ...*remoteTestActor) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost {
			return textResponse(http.StatusAccepted, "", nil), nil
		}
		for _, actor := range actors {
			if req.URL.String() == actor.id {
				body, err := json.Marshal(actor.document)
				if err != nil {
					return nil, err
				}
				resp := textResponse(actor.status, string(body), nil)
				resp.Request = req
				return resp, nil
			}
		}
		return textResponse(http.StatusNotFound, "", nil), nil
	})}
}

func postInbox(a *App, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	a.actor(w, req)
	return w
}

func followerActors(t *testing.T, a *App, userID int64) []string {
	t.Helper()
	followers, err := a.db.ActivityPubFollowers(userID)
	if err != nil {
		t.Fatal(err)
	}
	actors := []string{}
	for _, follower := range followers {
		actors = append(actors, follower.Actor)
	}
	return actors
}

func followActivity(actor string) string {
	return `{"type":"Follow","id":"` + actor + `/follow/1","actor":"` + actor + `","object":"` + memberActor + `"}`
}

func undoActivity(signer, followedBy string) string {
	return `{"type":"Undo","actor":"` + signer + `","object":{"type":"Follow","actor":"` + followedBy + `","object":"` + memberActor + `"}}`
}

func TestInboxAcceptsSignedFollowAndUndo(t *testing.T) {
	a := testApp(t)
	user, err := a.db.CreateUser("member", "member@example.com")
	if err != nil {
		t.Fatal(err)
	}
	alice := newRemoteActor(t, "https://remote.example/users/alice")
	a.outbound = remoteActors(alice)

	mastodon := func(body, algorithm string) *http.Request {
		req := unsignedInboxRequest(body)
		alice.signHeaders(t, req, algorithm, "(request-target)", "host", "date", "digest", "content-type")
		return req
	}
	for name, sign := range map[string]func(body string) *http.Request{
		"own signer":             func(body string) *http.Request { return alice.sign(t, body) },
		"mastodon, rsa-sha256":   func(body string) *http.Request { return mastodon(body, `algorithm="rsa-sha256",`) },
		"mastodon, hs2019":       func(body string) *http.Request { return mastodon(body, `algorithm="hs2019",`) },
		"mastodon, no algorithm": func(body string) *http.Request { return mastodon(body, "") },
	} {
		if w := postInbox(a, sign(followActivity(alice.id))); w.Code != http.StatusAccepted {
			t.Errorf("%s: follow status %d: %s", name, w.Code, w.Body.String())
		}
		if got := followerActors(t, a, user.ID); !slices.Equal(got, []string{alice.id}) {
			t.Errorf("%s: followers after follow: %v", name, got)
		}
		alice.rotateKey(t)
		if w := postInbox(a, sign(undoActivity(alice.id, alice.id))); w.Code != http.StatusAccepted {
			t.Errorf("%s: undo status %d after key rotation: %s", name, w.Code, w.Body.String())
		}
		if got := followerActors(t, a, user.ID); len(got) != 0 {
			t.Errorf("%s: followers after undo: %v", name, got)
		}
	}
}

func TestInboxRefusesUnverifiedActivities(t *testing.T) {
	alice := newRemoteActor(t, "https://remote.example/users/alice")
	mallory := newRemoteActor(t, "https://evil.example/users/mallory")
	all := []string{"(request-target)", "host", "date", "digest"}

	for name, forge := range map[string]func(t *testing.T, body string) *http.Request{
		"no signature":        func(_ *testing.T, body string) *http.Request { return unsignedInboxRequest(body) },
		"another actor's key": func(t *testing.T, body string) *http.Request { return mallory.sign(t, body) },
		"another actor's key under this key id": func(t *testing.T, body string) *http.Request {
			forger := *mallory
			forger.id = alice.id
			return forger.sign(t, body)
		},
		"changed body": func(t *testing.T, body string) *http.Request {
			req := alice.sign(t, strings.Replace(body, `"type"`, `"other"`, 1))
			changed := unsignedInboxRequest(body)
			changed.Header = req.Header
			return changed
		},
		"changed body and digest": func(t *testing.T, body string) *http.Request {
			req := unsignedInboxRequest(body)
			req.Header.Set("Signature", alice.sign(t, "{}").Header.Get("Signature"))
			return req
		},
		"other path": func(t *testing.T, body string) *http.Request {
			req := alice.sign(t, body)
			req.URL.Path, req.RequestURI = "/ap/users/member/inbox/", "/ap/users/member/inbox/"
			return req
		},
		"signed for another host": func(t *testing.T, body string) *http.Request {
			req := unsignedInboxRequest(body)
			req.Host = "evil.example"
			alice.signHeaders(t, req, "", all...)
			return req
		},
		"old date": func(t *testing.T, body string) *http.Request {
			req := unsignedInboxRequest(body)
			req.Header.Set("Date", time.Now().Add(-signatureMaxSkew-time.Minute).UTC().Format(http.TimeFormat))
			alice.signHeaders(t, req, "", all...)
			return req
		},
		"future date": func(t *testing.T, body string) *http.Request {
			req := unsignedInboxRequest(body)
			req.Header.Set("Date", time.Now().Add(signatureMaxSkew+time.Minute).UTC().Format(http.TimeFormat))
			alice.signHeaders(t, req, "", all...)
			return req
		},
		"digest not signed": func(t *testing.T, body string) *http.Request {
			req := unsignedInboxRequest(body)
			alice.signHeaders(t, req, "", "(request-target)", "host", "date")
			return req
		},
		"date not signed": func(t *testing.T, body string) *http.Request {
			req := unsignedInboxRequest(body)
			alice.signHeaders(t, req, "", "(request-target)", "host", "digest")
			return req
		},
		"target not signed": func(t *testing.T, body string) *http.Request {
			req := unsignedInboxRequest(body)
			alice.signHeaders(t, req, "", "host", "date", "digest")
			return req
		},
		"unknown algorithm": func(t *testing.T, body string) *http.Request {
			req := unsignedInboxRequest(body)
			alice.signHeaders(t, req, `algorithm="hmac-sha256",`, all...)
			return req
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := testApp(t)
			a.outbound = remoteActors(alice, mallory)
			user, err := a.db.CreateUser("member", "member@example.com")
			if err != nil {
				t.Fatal(err)
			}
			if w := postInbox(a, forge(t, followActivity(alice.id))); w.Code != http.StatusUnauthorized {
				t.Errorf("follow status %d", w.Code)
			}
			if got := followerActors(t, a, user.ID); len(got) != 0 {
				t.Errorf("forged follow stored: %v", got)
			}
			if err := a.db.UpsertActivityPubFollower(user.ID, alice.id, "https://remote.example/inbox"); err != nil {
				t.Fatal(err)
			}
			for _, body := range []string{
				undoActivity(alice.id, alice.id),
				`{"type":"Move","actor":"` + alice.id + `","object":"` + alice.id + `","target":"` + mallory.id + `"}`,
			} {
				if w := postInbox(a, forge(t, body)); w.Code != http.StatusUnauthorized {
					t.Errorf("status %d for %s", w.Code, body)
				}
			}
			if w := postInbox(a, forge(t, `{"type":"Delete","actor":"`+alice.id+`","object":"`+alice.id+`"}`)); w.Code != http.StatusAccepted {
				t.Errorf("delete status %d", w.Code)
			}
			if got := followerActors(t, a, user.ID); !slices.Equal(got, []string{alice.id}) {
				t.Errorf("forged activity changed followers: %v", got)
			}
		})
	}
}

func TestInboxUndoOnlyRemovesTheSigner(t *testing.T) {
	a := testApp(t)
	user, err := a.db.CreateUser("member", "member@example.com")
	if err != nil {
		t.Fatal(err)
	}
	alice := newRemoteActor(t, "https://remote.example/users/alice")
	mallory := newRemoteActor(t, "https://evil.example/users/mallory")
	a.outbound = remoteActors(alice, mallory)
	for _, actor := range []*remoteTestActor{alice, mallory} {
		if err := a.db.UpsertActivityPubFollower(user.ID, actor.id, "https://remote.example/inbox"); err != nil {
			t.Fatal(err)
		}
	}
	postInbox(a, mallory.sign(t, undoActivity(mallory.id, alice.id)))
	postInbox(a, alice.sign(t, `{"type":"Undo","actor":"`+alice.id+`","object":{"type":"Like","actor":"`+alice.id+`"}}`))
	if got := followerActors(t, a, user.ID); len(got) != 2 {
		t.Fatalf("expected both followers to stay, got %v", got)
	}
}

func TestInboxDelete(t *testing.T) {
	for name, test := range map[string]struct {
		status  int
		follows bool
		want    int
		fetches int
	}{
		"follower, key still served": {http.StatusOK, true, 0, 1},
		"follower, account gone":     {http.StatusGone, true, 0, 1},
		"follower, account missing":  {http.StatusNotFound, true, 0, 1},
		"follower, server failing":   {http.StatusBadGateway, true, 1, 1},
		"stranger":                   {http.StatusGone, false, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			a := testApp(t)
			user, err := a.db.CreateUser("member", "member@example.com")
			if err != nil {
				t.Fatal(err)
			}
			alice := newRemoteActor(t, "https://remote.example/users/alice")
			alice.status = test.status
			fetches := 0
			served := remoteActors(alice).Transport
			a.outbound = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				fetches++
				return served.RoundTrip(req)
			})}
			if test.follows {
				if err := a.db.UpsertActivityPubFollower(user.ID, alice.id, "https://remote.example/inbox"); err != nil {
					t.Fatal(err)
				}
			}
			w := postInbox(a, alice.sign(t, `{"type":"Delete","actor":"`+alice.id+`","object":"`+alice.id+`"}`))
			if w.Code != http.StatusAccepted {
				t.Errorf("status %d, want 202 so that the sender does not retry", w.Code)
			}
			if got := followerActors(t, a, user.ID); len(got) != test.want {
				t.Errorf("followers %v, want %d", got, test.want)
			}
			if fetches != test.fetches {
				t.Errorf("%d fetches, want %d", fetches, test.fetches)
			}
		})
	}
}

func TestInboxFollowReportsUnavailableActorAsTemporary(t *testing.T) {
	a := testApp(t)
	if _, err := a.db.CreateUser("member", "member@example.com"); err != nil {
		t.Fatal(err)
	}
	alice := newRemoteActor(t, "https://remote.example/users/alice")
	alice.status = http.StatusServiceUnavailable
	a.outbound = remoteActors(alice)
	if w := postInbox(a, alice.sign(t, followActivity(alice.id))); w.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want %d", w.Code, http.StatusBadGateway)
	}
}

func TestFetchRemoteActorRefusesCrossHostRedirect(t *testing.T) {
	a := testApp(t)
	victim := "https://remote.example/users/alice"
	impostor := newRemoteActor(t, victim)
	a.outbound = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "remote.example" {
			resp := textResponse(http.StatusFound, "", http.Header{"Location": {"https://evil.example/alice"}})
			resp.Request = req
			return resp, nil
		}
		body, err := json.Marshal(impostor.document)
		resp := textResponse(http.StatusOK, string(body), nil)
		resp.Request = req
		return resp, err
	})}
	if _, err := a.fetchRemoteActor(t.Context(), victim); err == nil {
		t.Fatal("another host answered for remote.example")
	}
}

// Two instances of the app talk to each other: a post delivered by one arrives
// at the other with a signature the other accepts.
func TestInboxAcceptsTheAppsOwnDeliveries(t *testing.T) {
	sender, receiver := testApp(t), testApp(t)
	sender.cfg.BaseURL, receiver.cfg.BaseURL = "https://sender.example", "https://receiver.example"
	network := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		target := map[string]*App{"sender.example": sender, "receiver.example": receiver}[req.URL.Host]
		incoming := httptest.NewRequest(req.Method, req.URL.RequestURI(), req.Body)
		incoming.Host = req.URL.Host
		incoming.Header = req.Header.Clone()
		w := httptest.NewRecorder()
		target.actor(w, incoming)
		resp := w.Result()
		resp.Request = req
		return resp, nil
	})}
	sender.outbound, receiver.outbound = network, network
	reader, err := sender.db.CreateUser("reader", "reader@example.com")
	if err != nil {
		t.Fatal(err)
	}
	author, err := receiver.db.CreateUser("author", "author@example.com")
	if err != nil {
		t.Fatal(err)
	}
	follow := activityPubActivity{Type: "Follow", Actor: "https://sender.example/ap/users/reader", Object: "https://receiver.example/ap/users/author"}
	if err := sender.deliverActivity(reader, "https://receiver.example/ap/users/author/inbox", follow); err != nil {
		t.Fatal(err)
	}
	if got := followerActors(t, receiver, author.ID); !slices.Equal(got, []string{follow.Actor}) {
		t.Fatalf("followers %v", got)
	}
}

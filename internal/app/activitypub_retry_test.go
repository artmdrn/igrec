package app

import (
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestNextActivityPubRetryIncreases(t *testing.T) {
	first := nextActivityPubRetry(1)
	second := nextActivityPubRetry(2)
	if !second.After(first) {
		t.Fatalf("expected later retry after more attempts: first=%s second=%s", first, second)
	}
}

func TestRetryActivityPubDeliveriesNoDue(t *testing.T) {
	a := testApp(t)
	delivered, failed, err := a.RetryActivityPubDeliveries(10)
	if err != nil {
		t.Fatal(err)
	}
	if delivered != 0 || failed != 0 {
		t.Fatalf("expected nothing retried, got delivered=%d failed=%d", delivered, failed)
	}
}

func TestRetryActivityPubDeliveriesMarksMissingUserFailed(t *testing.T) {
	a := testApp(t)
	if err := a.db.EnqueueActivityPubDelivery(999, "https://remote.example/inbox", []byte(`{"type":"Create"}`), time.Now().Add(-time.Minute), ""); err != nil {
		t.Fatal(err)
	}
	delivered, failed, err := a.RetryActivityPubDeliveries(10)
	if err != nil {
		t.Fatal(err)
	}
	if delivered != 0 || failed != 1 {
		t.Fatalf("expected one failed retry, got delivered=%d failed=%d", delivered, failed)
	}
}

func TestDeliveriesAreGivenUp(t *testing.T) {
	a := testApp(t)
	user, err := a.db.CreateUser("member", "member@example.com")
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	a.outbound = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		return textResponse(http.StatusInternalServerError, "broken", nil), nil
	})}
	if err := a.db.UpsertActivityPubFollower(user.ID, "https://down.example/users/x", "https://down.example/inbox"); err != nil {
		t.Fatal(err)
	}
	if err := a.db.EnqueueActivityPubDelivery(user.ID, "https://down.example/inbox", []byte(`{}`), time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	for range maxActivityPubAttempts + 5 {
		if _, err := a.db.Exec(`update activitypub_deliveries set next_at = ?`, time.Now().Add(-time.Minute).UTC()); err != nil {
			t.Fatal(err)
		}
		if _, _, err := a.RetryActivityPubDeliveries(10); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := a.db.PendingActivityPubDeliveryCount()
	if err != nil || pending != 0 || requests != maxActivityPubAttempts {
		t.Fatalf("pending=%d after %d requests, err=%v", pending, requests, err)
	}
	if got := followerActors(t, a, user.ID); len(got) != 1 {
		t.Fatalf("a server that is down for a while lost its followers: %v", got)
	}
}

func TestGoneInboxIsForgotten(t *testing.T) {
	a := testApp(t)
	user, err := a.db.CreateUser("member", "member@example.com")
	if err != nil {
		t.Fatal(err)
	}
	for actor, inbox := range map[string]string{
		"https://gone.example/users/a":  "https://gone.example/inbox",
		"https://gone.example/users/b":  "https://gone.example/inbox",
		"https://alive.example/users/c": "https://alive.example/inbox",
	} {
		if err := a.db.UpsertActivityPubFollower(user.ID, actor, inbox); err != nil {
			t.Fatal(err)
		}
	}
	a.outbound = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_, _ = io.Copy(io.Discard, req.Body)
		if req.URL.Host == "gone.example" {
			return textResponse(http.StatusGone, "", nil), nil
		}
		return textResponse(http.StatusAccepted, "", nil), nil
	})}
	post, err := a.db.CreatePost(user.ID, "ember", nil)
	if err != nil {
		t.Fatal(err)
	}

	check := func(how string) {
		t.Helper()
		if got := followerActors(t, a, user.ID); !slices.Equal(got, []string{"https://alive.example/users/c"}) {
			t.Errorf("%s: followers %v", how, got)
		}
		if pending, err := a.db.PendingActivityPubDeliveryCount(); err != nil || pending != 0 {
			t.Errorf("%s: %d deliveries still wait, err=%v", how, pending, err)
		}
	}
	a.deliverPost(post)
	check("new post")

	if err := a.db.UpsertActivityPubFollower(user.ID, "https://gone.example/users/a", "https://gone.example/inbox"); err != nil {
		t.Fatal(err)
	}
	if err := a.db.EnqueueActivityPubDelivery(user.ID, "https://gone.example/inbox", []byte(`{}`), time.Now().Add(-time.Minute), ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.RetryActivityPubDeliveries(10); err != nil {
		t.Fatal(err)
	}
	check("retry")
}

// Other servers keep the first key they see, so it must be the one in use.
func TestActivityPubKeyIsCreatedOnce(t *testing.T) {
	a := testApp(t)
	user, err := a.db.CreateUser("member", "member@example.com")
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 6)
	var wg sync.WaitGroup
	for i := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			keys[i], _ = a.activityPubPublicKey(user)
		}()
	}
	wg.Wait()
	if len(slices.Compact(keys)) != 1 || keys[0] == "" {
		t.Fatal("simultaneous requests saw different keys")
	}
}

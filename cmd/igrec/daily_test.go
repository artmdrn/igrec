package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"igrec.net/igrec/internal/app"
	emailpkg "igrec.net/igrec/internal/email"
	"igrec.net/igrec/internal/store"
)

func testDailyDB(t *testing.T) *store.DB {
	t.Helper()
	dailyEmailPause = 0
	dbPath := filepath.Join(t.TempDir(), "igrec.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestSendDailyEmailsStaysSilentBeforeEligibleOnThisDay(t *testing.T) {
	db := testDailyDB(t)
	user, err := db.CreateUser("reader", "reader@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetEmailOptIn(user.ID, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, post := range []struct {
		word string
		at   time.Time
	}{
		{word: "today", at: now},
		{word: "nearby", at: now.AddDate(-1, 0, -1)},
	} {
		if _, err := db.Exec(
			`insert into posts (user_id, word, created_at) values (?, ?, ?)`,
			user.ID, post.word, post.at.Format("2006-01-02 15:04:05"),
		); err != nil {
			t.Fatal(err)
		}
	}

	originalSend := sendPlainEmail
	t.Cleanup(func() { sendPlainEmail = originalSend })
	var body string
	sendPlainEmail = func(sender emailpkg.Resend, to, subject, sentBody string) error {
		if to != "reader@example.com" {
			t.Fatalf("unexpected recipient %q", to)
		}
		body = sentBody
		return nil
	}

	sent, err := sendDailyEmails(app.Config{
		BaseURL:        "https://igrec.net",
		DailyEmailFrom: "Y <_@igrec.net>",
	}, db)
	if err != nil {
		t.Fatal(err)
	}
	if sent != 1 {
		t.Fatalf("expected one email sent, got %d", sent)
	}
	if strings.Contains(body, "On this day") || strings.Contains(body, "nearby") || strings.Contains(body, "today") {
		t.Fatalf("expected no on-this-day copy before eligible prior-year word, got %q", body)
	}
}

func TestSendDailyEmailsSubjectReflectsWhetherUserPostedToday(t *testing.T) {
	db := testDailyDB(t)
	posted, err := db.CreateUser("posted", "posted@example.com")
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := db.CreateUser("waiting", "waiting@example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, userID := range []int64{posted.ID, waiting.ID} {
		if err := db.SetEmailOptIn(userID, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.CreatePost(posted.ID, "done", nil); err != nil {
		t.Fatal(err)
	}

	originalSend := sendPlainEmail
	t.Cleanup(func() { sendPlainEmail = originalSend })
	subjects := map[string]string{}
	replyTo := map[string]string{}
	sendPlainEmail = func(sender emailpkg.Resend, to, subject, sentBody string) error {
		subjects[to] = subject
		replyTo[to] = sender.ReplyTo
		return nil
	}

	cfg := app.Config{
		BaseURL:        "https://igrec.net",
		AppSecret:      "test-secret",
		DailyEmailFrom: "Y <_@igrec.net>",
	}
	sent, err := sendDailyEmails(cfg, db)
	if err != nil {
		t.Fatal(err)
	}
	if sent != 2 {
		t.Fatalf("expected two emails sent, got %d", sent)
	}
	if subjects["posted@example.com"] != ">" {
		t.Fatalf("expected posted user subject >, got %q", subjects["posted@example.com"])
	}
	if subjects["waiting@example.com"] != ">>" {
		t.Fatalf("expected waiting user subject >>, got %q", subjects["waiting@example.com"])
	}
	if want := "Y <" + app.ReplyAddress(cfg, waiting) + ">"; replyTo["waiting@example.com"] != want {
		t.Fatalf("expected signed reply address %q, got %q", want, replyTo["waiting@example.com"])
	}
}

func TestSendDailyPushesMarksSentAndPrunesStaleSubscriptions(t *testing.T) {
	db := testDailyDB(t)
	author, err := db.CreateUser("author", "author@example.com")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := db.CreateUser("reader", "reader@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateUserFollow(reader.ID, author.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreatePost(author.ID, "ember", nil); err != nil {
		t.Fatal(err)
	}

	keys := mustSubscriptionKeys(t)
	if err := db.UpsertPushSubscription(reader.ID, "https://push.example/ok", keys.p256dh, keys.auth); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertPushSubscription(reader.ID, "https://push.example/stale", keys.p256dh, keys.auth); err != nil {
		t.Fatal(err)
	}

	vapidPrivate, vapidPublic, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	cfg := app.Config{
		BaseURL:        "https://igrec.net",
		DailyEmailFrom: "Y <_@igrec.net>",
		VAPIDPublic:    vapidPublic,
		VAPIDPrivate:   vapidPrivate,
	}

	originalSend := sendWebPushNotification
	t.Cleanup(func() { sendWebPushNotification = originalSend })
	staleEndpoint := ""
	goodRequests := 0
	sendWebPushNotification = func(message []byte, subscription *webpush.Subscription, options *webpush.Options) (*http.Response, error) {
		var payload map[string]any
		if err := json.Unmarshal(message, &payload); err != nil {
			t.Fatalf("expected JSON payload, got %v", err)
		}
		if got := payload["url"]; got != app.NotificationURL {
			t.Fatalf("expected write target, got %#v", payload)
		}
		if options.Topic != "daily-prompt" {
			t.Fatalf("expected Topic header, got %q", options.Topic)
		}
		if options.TTL != 3600 {
			t.Fatalf("expected TTL 3600, got %d", options.TTL)
		}
		if options.Subscriber != "_@igrec.net" {
			t.Fatalf("expected mail subscriber, got %q", options.Subscriber)
		}
		if subscription.Endpoint == "https://push.example/stale" {
			staleEndpoint = subscription.Endpoint
			return &http.Response{
				StatusCode: http.StatusGone,
				Status:     "410 Gone",
				Body:       io.NopCloser(strings.NewReader("gone")),
			}, nil
		}
		goodRequests++
		return &http.Response{
			StatusCode: http.StatusCreated,
			Status:     "201 Created",
			Body:       io.NopCloser(strings.NewReader("ok")),
		}, nil
	}

	sentUsers, sentSubscriptions, err := sendDailyPushes(cfg, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sentUsers != 1 || sentSubscriptions != 1 {
		t.Fatalf("expected 1 pushed user and 1 live delivery, got users=%d deliveries=%d", sentUsers, sentSubscriptions)
	}
	if goodRequests != 1 {
		t.Fatalf("expected one successful push request, got %d", goodRequests)
	}
	subscriptions, err := db.PushSubscriptionsByUser(reader.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(subscriptions) != 1 || subscriptions[0].Endpoint != "https://push.example/ok" {
		t.Fatalf("expected stale subscription pruned, got %#v", subscriptions)
	}
	candidates, err := db.DailyPushCandidates("9999-12-31", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].SentCount != 1 {
		t.Fatalf("expected total send count recorded, got %#v", candidates)
	}
	if staleEndpoint != "https://push.example/stale" {
		t.Fatalf("expected stale endpoint hit, got %q", staleEndpoint)
	}
}

func TestDailyJobContinuesAfterFailures(t *testing.T) {
	db := testDailyDB(t)
	keys := mustSubscriptionKeys(t)
	for _, name := range []string{"first", "second", "third"} {
		user, err := db.CreateUser(name, name+"@example.com")
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetEmailOptIn(user.ID, true); err != nil {
			t.Fatal(err)
		}
		for _, device := range []string{"unreachable", "refusing", "working"} {
			if name == "first" && device == "working" {
				continue
			}
			if err := db.UpsertPushSubscription(user.ID, "https://push.example/"+name+"/"+device, keys.p256dh, keys.auth); err != nil {
				t.Fatal(err)
			}
		}
	}
	vapidPrivate, vapidPublic, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	cfg := app.Config{BaseURL: "https://igrec.net", DailyEmailFrom: "Y <_@igrec.net>", VAPIDPublic: vapidPublic, VAPIDPrivate: vapidPrivate}

	originalEmail, originalPush := sendPlainEmail, sendWebPushNotification
	t.Cleanup(func() { sendPlainEmail, sendWebPushNotification = originalEmail, originalPush })
	var mailed, pushed []string
	sendPlainEmail = func(_ emailpkg.Resend, to, _, _ string) error {
		if to == "first@example.com" {
			return errors.New("address refused")
		}
		mailed = append(mailed, to)
		return nil
	}
	sendWebPushNotification = func(_ []byte, subscription *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
		status := http.StatusCreated
		switch filepath.Base(subscription.Endpoint) {
		case "unreachable":
			return nil, errors.New("connection refused")
		case "refusing":
			status = http.StatusForbidden
		default:
			pushed = append(pushed, subscription.Endpoint)
		}
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(strings.NewReader(""))}, nil
	}

	err = sendDailyPrompts(cfg, db)
	if err == nil || !strings.Contains(err.Error(), "daily email to @first: address refused") || !strings.Contains(err.Error(), "daily push to @second") {
		t.Errorf("expected every failure in the error, got %v", err)
	}
	if want := []string{"second@example.com", "third@example.com"}; !slices.Equal(mailed, want) {
		t.Errorf("mailed %v, want %v", mailed, want)
	}
	if want := []string{"https://push.example/second/working", "https://push.example/third/working"}; !slices.Equal(pushed, want) {
		t.Errorf("pushed %v, want %v", pushed, want)
	}

	today := time.Now().UTC().Format(time.DateOnly)
	emails, err := db.DailyEmailCandidates(today, 10)
	if err != nil {
		t.Fatal(err)
	}
	pushes, err := db.DailyPushCandidates(today, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(emails) != 1 || emails[0].User.Username != "first" || len(pushes) != 1 || pushes[0].User.Username != "first" {
		t.Errorf("expected only @first to stay unserved, got %d emails and %d pushes", len(emails), len(pushes))
	}
	if subscriptions, err := db.PushSubscriptionsByUser(pushes[0].User.ID); err != nil || len(subscriptions) != 2 {
		t.Errorf("a refused push must not delete the subscription, got %d, err=%v", len(subscriptions), err)
	}
}

func TestDailyPushPayloadIncludesWriteTarget(t *testing.T) {
	payload, err := dailyPushPayload(store.DailyPushCandidate{
		Post: sql.Null[store.Post]{
			V:     store.Post{Username: "author", Word: "ember"},
			Valid: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatal(err)
	}
	if got["title"] != "igrec" || got["url"] != app.NotificationURL {
		t.Fatalf("unexpected payload %#v", got)
	}
	if got["body"] != "@author said: ember\nreply with one word." {
		t.Fatalf("unexpected body %#v", got["body"])
	}
}

type subscriptionKeys struct {
	p256dh string
	auth   string
}

func mustSubscriptionKeys(t *testing.T) subscriptionKeys {
	t.Helper()
	privateKey, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	return subscriptionKeys{
		p256dh: base64.RawURLEncoding.EncodeToString(privateKey.PublicKey().Bytes()),
		auth:   base64.RawURLEncoding.EncodeToString(auth),
	}
}

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"igrec.net/igrec/internal/app"
	emailpkg "igrec.net/igrec/internal/email"
	"igrec.net/igrec/internal/store"
)

var (
	sendPlainEmail = func(sender emailpkg.Resend, to, subject, body string) error {
		return sender.SendPlain(to, subject, body)
	}
	sendWebPushNotification = webpush.SendNotification
)

// dailyEmailPause keeps the job below the request rate that Resend accepts.
var dailyEmailPause = 600 * time.Millisecond

// sendDailyEmails sends every mail it can. The error covers the ones it could
// not send.
func sendDailyEmails(cfg app.Config, db *store.DB) (int, error) {
	sentOn := time.Now().UTC().Format(time.DateOnly)
	candidates, err := db.DailyEmailCandidates(sentOn, 500)
	if err != nil {
		return 0, err
	}

	sent := 0
	var failures []error
	for i, candidate := range candidates {
		if i > 0 {
			time.Sleep(dailyEmailPause)
		}
		if err := sendDailyEmail(cfg, db, candidate, sentOn); err != nil {
			failures = append(failures, fmt.Errorf("daily email to @%s: %w", candidate.User.Username, err))
			continue
		}
		sent++
	}
	return sent, errors.Join(failures...)
}

func sendDailyEmail(cfg app.Config, db *store.DB, candidate store.DailyEmailCandidate, sentOn string) error {
	unsubscribeToken, err := db.UnsubscribeTokenForUser(candidate.User.ID, app.NewShortToken)
	if err != nil {
		return err
	}
	unsubscribe := fmt.Sprintf("%s/u/%s", cfg.BaseURL, unsubscribeToken)
	onThisDayWord := ""
	onThisDay, err := db.PostsOnThisDay(candidate.User.ID, time.Now())
	if err != nil {
		return err
	}
	if len(onThisDay) > 0 {
		onThisDayWord = onThisDay[0].Word
	}
	body := emailpkg.DailyPrompt("", "", candidate.SentCount == 0, unsubscribe, onThisDayWord)
	if candidate.Post.Valid {
		post := candidate.Post.V
		body = emailpkg.DailyPrompt(post.Username, post.Word, candidate.SentCount == 0, unsubscribe, onThisDayWord)
	}
	subject := ">>"
	if candidate.PostedOnSend {
		subject = ">"
	}
	err = sendPlainEmail(emailpkg.Resend{
		APIKey:  cfg.ResendAPIKey,
		From:    cfg.DailyEmailFrom,
		ReplyTo: fmt.Sprintf("Y <%s>", app.ReplyAddress(cfg, candidate.User)),
		Headers: map[string]string{
			"List-Unsubscribe":      "<" + unsubscribe + ">",
			"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
		},
	}, candidate.User.Email, subject, body)
	if err != nil {
		return err
	}
	return db.MarkDailyEmailSent(candidate.User.ID, sentOn)
}

// sendDailyPushes reaches every device it can. The error covers the others.
func sendDailyPushes(cfg app.Config, db *store.DB, client webpush.HTTPClient) (int, int, error) {
	if cfg.VAPIDPublic == "" || cfg.VAPIDPrivate == "" {
		return 0, 0, nil
	}

	sentOn := time.Now().UTC().Format(time.DateOnly)
	candidates, err := db.DailyPushCandidates(sentOn, 500)
	if err != nil {
		return 0, 0, err
	}

	options := &webpush.Options{
		HTTPClient:      client,
		Subscriber:      pushSubscriber(cfg),
		TTL:             3600,
		Topic:           "daily-prompt",
		Urgency:         webpush.UrgencyHigh,
		VAPIDPublicKey:  cfg.VAPIDPublic,
		VAPIDPrivateKey: cfg.VAPIDPrivate,
	}

	sentUsers := 0
	sentSubscriptions := 0
	var failures []error
	for _, candidate := range candidates {
		delivered, err := sendDailyPush(db, candidate, options)
		if err != nil {
			failures = append(failures, fmt.Errorf("daily push to @%s: %w", candidate.User.Username, err))
		}
		if delivered == 0 {
			continue
		}
		sentSubscriptions += delivered
		sentUsers++
		if err := db.MarkDailyPushSent(candidate.User.ID, sentOn); err != nil {
			failures = append(failures, fmt.Errorf("daily push to @%s: %w", candidate.User.Username, err))
		}
	}
	return sentUsers, sentSubscriptions, errors.Join(failures...)
}

func sendDailyPush(db *store.DB, candidate store.DailyPushCandidate, options *webpush.Options) (int, error) {
	subscriptions, err := db.PushSubscriptionsByUser(candidate.User.ID)
	if err != nil {
		return 0, err
	}
	payload, err := dailyPushPayload(candidate)
	if err != nil {
		return 0, err
	}

	delivered := 0
	var failures []error
	for _, subscription := range subscriptions {
		resp, err := sendWebPushNotification(payload, &webpush.Subscription{
			Endpoint: subscription.Endpoint,
			Keys: webpush.Keys{
				Auth:   subscription.Auth,
				P256dh: subscription.P256DH,
			},
		}, options)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()

		switch resp.StatusCode {
		case http.StatusOK, http.StatusCreated, http.StatusAccepted:
			delivered++
		case http.StatusGone, http.StatusNotFound:
			if err := db.DeletePushSubscription(candidate.User.ID, subscription.Endpoint); err != nil {
				failures = append(failures, err)
			}
		default:
			// Not a reason to delete it: a wrong VAPID key is refused by
			// every push service and would wipe all subscriptions.
			failures = append(failures, fmt.Errorf("push service %s answered %s", endpointHost(subscription.Endpoint), resp.Status))
		}
	}
	return delivered, errors.Join(failures...)
}

// endpointHost names the push service. The rest of the URL identifies a device
// and stays out of the logs.
func endpointHost(endpoint string) string {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return "?"
	}
	return parsed.Host
}

func dailyPushPayload(candidate store.DailyPushCandidate) ([]byte, error) {
	body := ">_"
	if candidate.Post.Valid {
		post := candidate.Post.V
		body = fmt.Sprintf("@%s said: %s", post.Username, post.Word)
	}
	if candidate.SentCount == 0 {
		body += "\nreply with one word."
	}
	return json.Marshal(map[string]any{
		"title": "igrec",
		"body":  body,
		"url":   app.NotificationURL,
		"tag":   "daily-prompt",
	})
}

func pushSubscriber(cfg app.Config) string {
	if address, err := mail.ParseAddress(cfg.DailyEmailFrom); err == nil && address.Address != "" {
		return address.Address
	}
	return cfg.BaseURL
}

func printDailyEmailStatus(db *store.DB) error {
	sentOn := time.Now().UTC().Format(time.DateOnly)
	candidates, err := db.DailyEmailCandidates(sentOn, 1000)
	if err != nil {
		return err
	}
	withPost := 0
	first := 0
	for _, candidate := range candidates {
		if candidate.Post.Valid {
			withPost++
		}
		if candidate.SentCount == 0 {
			first++
		}
	}
	log.Printf("daily email pending=%d with_word=%d first_email=%d sent_on=%s", len(candidates), withPost, first, sentOn)
	for _, candidate := range candidates {
		word := ""
		if candidate.Post.Valid {
			word = " @" + candidate.Post.V.Username + " " + candidate.Post.V.Word
		}
		log.Printf("daily email candidate user=@%s email=%s sent_count=%d%s", candidate.User.Username, candidate.User.Email, candidate.SentCount, word)
	}
	return nil
}

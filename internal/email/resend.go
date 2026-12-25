package email

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

type Resend struct {
	APIKey  string
	From    string
	ReplyTo string
	Headers map[string]string
	Client  *http.Client // optional, for tests
}

var defaultClient = &http.Client{Timeout: 15 * time.Second}

func (r Resend) SendPlain(to, subject, body string) error {
	if r.APIKey == "" {
		return fmt.Errorf("RESEND_API_KEY is not configured")
	}
	if r.From == "" {
		r.From = "Y <!@igrec.net>"
	}
	payload := map[string]any{
		"from":    r.From,
		"to":      []string{to},
		"subject": subject,
		"text":    body,
	}
	headers := map[string]string{
		"BIMI-Selector": "v=BIMI1; s=default;",
	}
	for key, value := range r.Headers {
		headers[key] = value
	}
	payload["headers"] = headers
	if r.ReplyTo != "" {
		payload["reply_to"] = r.ReplyTo
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	client := r.Client
	if client == nil {
		client = defaultClient
	}
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequest(http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(data))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+r.APIKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "igrec/0.1 (+https://igrec.net)")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		answer, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests && attempt < 3 {
			time.Sleep(retryAfter(resp.Header))
			continue
		}
		if resp.StatusCode >= 300 {
			return fmt.Errorf("resend returned %s: %s", resp.Status, string(answer))
		}
		return nil
	}
}

// retryAfter follows the server's wish up to 5 seconds, because someone may be
// waiting for a login link.
func retryAfter(header http.Header) time.Duration {
	seconds, err := strconv.Atoi(header.Get("Retry-After"))
	if err != nil {
		seconds = 1
	}
	return time.Duration(min(max(seconds, 0), 5)) * time.Second
}

func DailyPrompt(username, value string, first bool, unsubscribeURL, onThisDayWord string) string {
	body := ">_\n"
	if username != "" && value != "" {
		body = fmt.Sprintf("@%s said: %s\n\n>_\n", username, value)
	}
	if onThisDayWord != "" {
		body += "\nOn this day last year, you said: " + onThisDayWord + ".\n"
	}
	if first {
		body += "\nreply with one word. it will post to igrec.\n"
	}
	if unsubscribeURL != "" {
		body += "\nstop it: " + unsubscribeURL + "\n"
	}
	return body
}

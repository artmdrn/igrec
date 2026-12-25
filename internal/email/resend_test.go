package email

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (fn transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestSendPlainRetriesWhenRateLimited(t *testing.T) {
	for name, test := range map[string]struct {
		statuses []int
		wantErr  bool
	}{
		"accepted":           {[]int{200}, false},
		"limited, then sent": {[]int{429, 429, 200}, false},
		"still limited":      {[]int{429, 429, 429}, true},
		"refused":            {[]int{422}, true},
	} {
		t.Run(name, func(t *testing.T) {
			var bodies []string
			client := &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				bodies = append(bodies, string(body))
				if len(bodies) > len(test.statuses) {
					t.Fatalf("unexpected request %d", len(bodies))
				}
				return &http.Response{
					StatusCode: test.statuses[len(bodies)-1],
					Header:     http.Header{"Retry-After": {"0"}},
					Body:       io.NopCloser(strings.NewReader("{}")),
				}, nil
			})}
			err := Resend{APIKey: "test", Client: client}.SendPlain("to@example.com", ">", "ember")
			if (err != nil) != test.wantErr {
				t.Errorf("err = %v, want error %v", err, test.wantErr)
			}
			if len(bodies) != len(test.statuses) {
				t.Errorf("%d requests, want %d", len(bodies), len(test.statuses))
			}
			for _, body := range bodies {
				if !strings.Contains(body, `"to@example.com"`) {
					t.Errorf("request without the message: %q", body)
				}
			}
		})
	}
	if defaultClient.Timeout == 0 {
		t.Error("the default client must have a timeout")
	}
}

func TestDailyPromptIncludesOnThisDayWord(t *testing.T) {
	body := DailyPrompt("author", "ember", false, "https://igrec.net/u/token", "marble")

	if !strings.Contains(body, "@author said: ember\n\n>_\n") {
		t.Fatalf("expected source word prompt, got %q", body)
	}
	if !strings.Contains(body, "\nOn this day last year, you said: marble.\n") {
		t.Fatalf("expected on-this-day line, got %q", body)
	}
	if strings.Contains(body, "reply with one word") {
		t.Fatalf("did not expect first-email help text, got %q", body)
	}
}

func TestDailyPromptOmitsOnThisDayWhenEmpty(t *testing.T) {
	body := DailyPrompt("", "", true, "", "")

	if strings.Contains(body, "On this day") {
		t.Fatalf("did not expect on-this-day line, got %q", body)
	}
	if !strings.Contains(body, "\nreply with one word. it will post to igrec.\n") {
		t.Fatalf("expected first-email help text, got %q", body)
	}
}

func TestDailyPromptKeepsStreakToneInformational(t *testing.T) {
	body := strings.ToLower(DailyPrompt("author", "ember", true, "https://igrec.net/u/token", "marble"))

	for _, phrase := range []string{
		"streak",
		"missed",
		"don't forget",
		"keep it going",
		"you haven't",
		"you have not",
	} {
		if strings.Contains(body, phrase) {
			t.Fatalf("expected informational daily prompt without %q, got %q", phrase, body)
		}
	}
}

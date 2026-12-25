package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"igrec.net/igrec/internal/store"
	"igrec.net/igrec/internal/word"
)

type inboundAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Data        string `json:"data"`
}

func (a *App) inboundEmail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if a.cfg.AppSecret != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Igrec-Secret")), []byte(a.cfg.AppSecret)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !a.allowRate("inbound:"+clientKey(r), 60, time.Minute) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
		return
	}
	var payload struct {
		From         string              `json:"from"`
		FromVerified bool                `json:"from_verified"`
		To           string              `json:"to"`
		Text         string              `json:"text"`
		Attachments  []inboundAttachment `json:"attachments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	value, err := firstInboundWord(payload.Text)
	if err != nil {
		http.Error(w, "no word found", http.StatusBadRequest)
		return
	}
	if !payload.FromVerified {
		payload.From = ""
	}
	user, err := a.inboundUser(payload.From, payload.To)
	if err != nil {
		http.Error(w, "sender is not an igrec user", http.StatusNotFound)
		return
	}
	var imageURL *string
	for _, attachment := range payload.Attachments {
		raw, err := base64.StdEncoding.DecodeString(attachment.Data)
		if err != nil {
			continue
		}
		if contentType := http.DetectContentType(raw); contentType != "image/jpeg" && contentType != "image/png" {
			continue
		}
		uploaded, err := a.storeImageBytes(raw)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		imageURL = &uploaded
		break
	}
	post, err := a.db.CreatePost(user.ID, value, imageURL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	go a.deliverPost(post)
	writeJSON(w, "application/json; charset=utf-8", map[string]any{"ok": true, "post": post})
}

// bareAddress returns the bare lower-case address.
func bareAddress(raw string) string {
	addr, err := mail.ParseAddress(raw)
	if err == nil {
		return strings.ToLower(strings.TrimSpace(addr.Address))
	}
	return strings.ToLower(strings.TrimSpace(raw))
}

// inboundUser accepts mail from the address on the account, or mail sent to
// the signed reply address that only the account's own daily mail carries. The
// caller must clear from unless the mail server verified it.
func (a *App) inboundUser(from, to string) (store.User, error) {
	if user, err := a.db.UserByEmail(bareAddress(from)); err == nil {
		return user, nil
	}
	for _, recipient := range strings.Split(to, ",") {
		if user, err := a.userFromReplyAddress(recipient); err == nil {
			return user, nil
		}
	}
	return store.User{}, errors.New("sender is not an igrec user")
}

const replyDomain = "igrec.net"

// ReplyAddress is the reply address of a user's daily mail. It works as a
// credential for posting by email, so it must appear only in mail to that user.
func ReplyAddress(cfg Config, user store.User) string {
	return fmt.Sprintf("_+%d.%s@%s", user.ID, replySignature(cfg, user.ID), replyDomain)
}

// replySignature is 80 bits in lower case, because mail systems may change the
// case of an address.
func replySignature(cfg Config, userID int64) string {
	mac := hmac.New(sha256.New, []byte(signingSecret(cfg)))
	_, _ = fmt.Fprintf(mac, "reply-address:%d", userID)
	return strings.ToLower(base32.StdEncoding.EncodeToString(mac.Sum(nil)[:10]))
}

func (a *App) userFromReplyAddress(raw string) (store.User, error) {
	invalid := errors.New("not a signed reply address")
	local, domain, _ := strings.Cut(bareAddress(raw), "@")
	tag, tagged := strings.CutPrefix(local, "_+")
	rawID, signature, signed := strings.Cut(tag, ".")
	id, err := strconv.ParseInt(rawID, 10, 64)
	if domain != replyDomain || !tagged || !signed || err != nil {
		return store.User{}, invalid
	}
	if !hmac.Equal([]byte(signature), []byte(replySignature(a.cfg, id))) {
		return store.User{}, invalid
	}
	user, err := a.db.UserByID(id)
	if err != nil || user.SuspendedAt.Valid {
		return store.User{}, invalid
	}
	return user, nil
}

func firstInboundWord(text string) (string, error) {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" ||
			strings.HasPrefix(line, ">") ||
			strings.HasPrefix(line, "--") ||
			strings.Contains(line, ":") ||
			strings.HasPrefix(strings.ToLower(line), "on ") {
			continue
		}
		if value, err := word.Normalize(line); err == nil {
			return value, nil
		}
	}
	return "", errors.New("no word found")
}

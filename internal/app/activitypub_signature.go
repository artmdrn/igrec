package app

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// signatureMaxSkew bounds how old a signed request may be, and how far ahead a
// sender's clock may run.
const signatureMaxSkew = time.Hour

var signatureParamPattern = regexp.MustCompile(`([A-Za-z]+)="([^"]*)"`)

// activityPubSignature is a draft-cavage HTTP signature that covers this
// request and its body. Whether the key made it is still to be checked.
type activityPubSignature struct {
	keyID     string
	signed    string
	signature []byte
}

// parseActivityPubSignature does every check that needs no key, so that junk
// is refused before the sender's server is contacted.
func parseActivityPubSignature(r *http.Request, baseURL string, body []byte) (activityPubSignature, error) {
	params := map[string]string{}
	for _, match := range signatureParamPattern.FindAllStringSubmatch(r.Header.Get("Signature"), -1) {
		params[match[1]] = match[2]
	}
	signature, err := base64.StdEncoding.DecodeString(params["signature"])
	if err != nil || len(signature) == 0 || params["keyId"] == "" {
		return activityPubSignature{}, errors.New("missing or malformed signature")
	}
	switch params["algorithm"] {
	case "", "rsa-sha256", "hs2019":
	default:
		return activityPubSignature{}, errors.New("unsupported signature algorithm")
	}

	names := strings.Fields(strings.ToLower(params["headers"]))
	covered := map[string]bool{}
	lines := make([]string, 0, len(names))
	for _, name := range names {
		covered[name] = true
		var value string
		switch name {
		case "(request-target)":
			value = strings.ToLower(r.Method) + " " + r.RequestURI
		case "host":
			value = r.Host
		default:
			value = strings.Join(r.Header.Values(name), ", ")
		}
		lines = append(lines, name+": "+value)
	}
	for _, name := range []string{"(request-target)", "host", "date", "digest"} {
		if !covered[name] {
			return activityPubSignature{}, errors.New("signature does not cover " + name)
		}
	}

	if base, err := url.Parse(baseURL); err != nil || !strings.EqualFold(r.Host, base.Host) {
		return activityPubSignature{}, errors.New("signature is for another host")
	}
	date, err := http.ParseTime(r.Header.Get("Date"))
	if err != nil || time.Since(date).Abs() > signatureMaxSkew {
		return activityPubSignature{}, errors.New("signature date is outside the accepted window")
	}
	if !digestMatches(r.Header.Values("Digest"), body) {
		return activityPubSignature{}, errors.New("digest does not match the body")
	}
	return activityPubSignature{keyID: params["keyId"], signed: strings.Join(lines, "\n"), signature: signature}, nil
}

func digestMatches(headers []string, body []byte) bool {
	sum := sha256.Sum256(body)
	want := base64.StdEncoding.EncodeToString(sum[:])
	for _, digest := range strings.Split(strings.Join(headers, ","), ",") {
		algorithm, value, _ := strings.Cut(strings.TrimSpace(digest), "=")
		if strings.EqualFold(algorithm, "SHA-256") {
			return subtle.ConstantTimeCompare([]byte(value), []byte(want)) == 1
		}
	}
	return false
}

// verify checks the signature against the key that the actor publishes.
func (s activityPubSignature) verify(actorID string, actor remoteActor) error {
	if actor.ID != actorID || actor.PublicKey.Owner != actorID || actor.PublicKey.ID != s.keyID {
		return errors.New("signing key does not belong to the actor")
	}
	key, err := parseRSAPublicKey(actor.PublicKey.PEM)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(s.signed))
	return rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], s.signature)
}

func parseRSAPublicKey(raw string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(raw))
	if block == nil {
		return nil, errors.New("actor has no public key")
	}
	if block.Type == "RSA PUBLIC KEY" {
		return x509.ParsePKCS1PublicKey(block.Bytes)
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("actor key is not an RSA key")
	}
	return key, nil
}

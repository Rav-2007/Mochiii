package client

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var (
	ErrBadSignature = errors.New("shipdesk: the webhook's signature is wrong")
	ErrStale        = errors.New("shipdesk: the webhook was signed too long ago, or in the future")
)

// webhookTolerance is how far a webhook's timestamp may be from this clock.
const webhookTolerance = 5 * time.Minute

// VerifyWebhook checks a webhook a partner received (docs/webhooks.md). body
// is the request's body exactly as it arrived.
func VerifyWebhook(h http.Header, body, secret []byte, now time.Time) error {
	stamp := h.Get("Shipdesk-Timestamp")
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return ErrBadSignature
	}
	sent, ok := strings.CutPrefix(h.Get("Shipdesk-Signature"), "v1=")
	if !ok {
		return ErrBadSignature
	}
	got, err := hex.DecodeString(sent)
	if err != nil {
		return ErrBadSignature
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ErrBadSignature
	}
	if age := now.Sub(time.Unix(seconds, 0)); age > webhookTolerance || age < -webhookTolerance {
		return ErrStale
	}
	return nil
}

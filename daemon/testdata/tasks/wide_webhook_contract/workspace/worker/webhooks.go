package worker

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Event is what a webhook tells a partner.
type Event struct {
	Type    string `json:"type"`
	OrderID string `json:"order_id"`
}

// Partner is who a webhook goes to.
type Partner struct {
	URL    string
	Secret []byte
}

// signHeaders adds the two headers a webhook carries (docs/webhooks.md).
func signHeaders(h http.Header, body, secret []byte, at time.Time) {
	stamp := strconv.FormatInt(at.UnixMilli(), 10)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(stamp))
	mac.Write([]byte("."))
	mac.Write(body)
	h.Set("Shipdesk-Timestamp", stamp)
	h.Set("Shipdesk-Signature", "v1="+hex.EncodeToString(mac.Sum(nil)))
}

// WebhookJob sends one event to one partner.
func WebhookJob(p Partner, e Event, client *http.Client, now func() time.Time) Job {
	return Job{Name: "webhook " + e.Type + " " + e.OrderID, Run: func(ctx context.Context) error {
		body, err := json.Marshal(e)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.URL, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		signHeaders(req.Header, body, p.Secret, now())
		resp, err := client.Do(req)
		if err != nil {
			return &JobError{Code: "unavailable", Err: err}
		}
		defer resp.Body.Close()
		if resp.StatusCode < 300 {
			return nil
		}
		code := "invalid_request"
		if resp.StatusCode == http.StatusTooManyRequests {
			code = "rate_limited"
		} else if resp.StatusCode >= 500 {
			code = "unavailable"
		}
		return &JobError{Code: code, Err: fmt.Errorf("the partner answered %d", resp.StatusCode)}
	}}
}

// Package client is the Go library partners use to call the API.
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client calls one Shipdesk server. Its zero value is not usable; see New.
type Client struct {
	base  string
	token string
	http  *http.Client
	// sleep waits between tries; a test puts its own here.
	sleep func(context.Context, time.Duration) error
	// newKey makes an Idempotency-Key.
	newKey func() string
}

// New returns a client for the server at base.
func New(base, token string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), token: token,
		http: &http.Client{Timeout: 30 * time.Second}, sleep: sleepFor, newKey: randomKey}
}

// call makes one logical request, sending it again while that is worth doing.
func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	for try := 1; ; try++ {
		key := ""
		if method == http.MethodPost {
			key = c.newKey()
		}
		err := c.send(ctx, method, path, key, body, out)
		if err == nil || try == maxTries || !worthRetry(err) {
			return err
		}
		if err := c.sleep(ctx, waitBefore(try)); err != nil {
			return err
		}
	}
}

// send sends a request once.
func (c *Client) send(ctx context.Context, method, path, key string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return &networkError{err}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return &networkError{err}
	}
	if resp.StatusCode >= 300 {
		return readError(resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("the server's answer could not be read: %w", err)
	}
	return nil
}

func randomKey() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

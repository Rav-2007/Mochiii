package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
)

// serveWebhooks shows a partner the headers a webhook with their body would
// carry, so they can test their receiver (docs/webhooks.md).
func (s *Server) serveWebhooks(w http.ResponseWriter, r *http.Request, path []string) {
	if r.Method != http.MethodPost || len(path) != 1 || path[0] != "test" {
		writeError(w, codeNotFound, "no such call")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeError(w, codeInvalid, "the body could not be read")
		return
	}
	stamp := strconv.FormatInt(s.now().Unix(), 10)
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	writeJSON(w, http.StatusOK, map[string]string{
		"Shipdesk-Timestamp": stamp,
		"Shipdesk-Signature": "v1=" + hex.EncodeToString(mac.Sum(nil)),
	})
}

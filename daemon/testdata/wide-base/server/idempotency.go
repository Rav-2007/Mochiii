package server

import (
	"bytes"
	"net/http"
	"sync"
)

// seenKeys is the answers already given to each Idempotency-Key.
type seenKeys struct {
	mu      sync.Mutex
	answers map[string]savedAnswer
}

type savedAnswer struct {
	status int
	body   []byte
}

func newSeenKeys() *seenKeys { return &seenKeys{answers: map[string]savedAnswer{}} }

// recorder keeps a copy of an answer.
type recorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *recorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(p []byte) (int, error) {
	r.body.Write(p)
	return r.ResponseWriter.Write(p)
}

// once runs a call that creates something, or gives the first answer again
// when its key was seen before. Only a success is kept: a call that failed
// created nothing, and may be sent again with the same key.
func (s *Server) once(w http.ResponseWriter, r *http.Request, call http.HandlerFunc) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		call(w, r)
		return
	}
	key = r.URL.Path + " " + key
	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	if a, ok := s.seen.answers[key]; ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		_, _ = w.Write(a.body)
		return
	}
	rec := &recorder{ResponseWriter: w, status: http.StatusOK}
	call(rec, r)
	if rec.status < 300 {
		s.seen.answers[key] = savedAnswer{status: rec.status, body: rec.body.Bytes()}
	}
}

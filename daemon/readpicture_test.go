package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// readFileAllowed is the settings that let the model call read_file.
var readFileAllowed = MCPConfig{Enabled: true, Builtin: MCPBuiltinConfig{Tools: map[string]string{"read_file": "allow"}}}

// writePicture puts a real PNG in the server's workspace and returns its name.
func writePicture(t *testing.T, s *Server, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.workspace, name), testPNG(t, 64, 32, ""), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// READ_FILE ON A PICTURE GIVES A MODEL THAT CAN SEE THE PICTURE, not its bytes
// as text -- the Windows screenshot that was answered "all I got was its raw
// binary bytes".
//
// Neuter check: drop the isPictureFile branch from builtinReadFile -- the
// result is the PNG's bytes and no picture is sent.
func TestReadFileOnAPictureShowsItToAModelThatCanSee(t *testing.T) {
	base, _, bodies := agentUpstream(t,
		toolCallSSE("c1", "builtin__read_file", `{"path":"Screenshot 1.png"}`),
		textSSE("It shows a gradient."),
	)
	s := loopServer(t, base, readFileAllowed)
	writePicture(t, s, "Screenshot 1.png")
	if _, _, err := runLoop(t, s); err != nil {
		t.Fatal(err)
	}
	if len(*bodies) != 2 {
		t.Fatalf("%d requests, want 2", len(*bodies))
	}
	if got := allPictures(t, (*bodies)[1]); len(got) != 1 || got[0].X != 64 || got[0].Y != 32 {
		t.Fatalf("the model was shown %v, want the 64×32 picture", got)
	}
	result := toolResultText(t, (*bodies)[1])
	if !strings.Contains(result, "Screenshot 1.png is a picture (png, 64×32") || strings.Contains(result, "PNG\r\n") {
		t.Errorf("the tool result is %q, want the picture named, not its bytes", result)
	}
}

// A ranged read of a picture is the picture too: lines of a PNG mean nothing.
func TestARangedReadOfAPictureIsThePicture(t *testing.T) {
	s := builtinTestServer(t)
	writePicture(t, s, "a.png")
	res, err := s.builtinReadFile(context.Background(), json.RawMessage(`{"path":"a.png","start_line":1,"end_line":5}`))
	if err != nil || res.IsError || len(res.Images) != 1 {
		t.Fatalf("a ranged read of a picture = %+v, %v; want the picture", res, err)
	}
}

// A file named .png that is not one is read as the text it is.
func TestAFileThatOnlyLooksLikeAPictureIsReadAsText(t *testing.T) {
	s := builtinTestServer(t)
	if err := os.WriteFile(filepath.Join(s.workspace, "notes.png"), []byte("just words\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := s.builtinReadFile(context.Background(), json.RawMessage(`{"path":"notes.png"}`))
	if err != nil || res.IsError || len(res.Images) != 0 || res.Content != "just words\n" {
		t.Fatalf("notes.png = %+v, %v; want its text", res, err)
	}
}

// A MODEL THAT CANNOT SEE GETS THE TEXT IN THE PICTURE read_file returned,
// read by the built-in OCR -- not nothing, and not the bytes. It refuses the
// picture once; the request goes again with the text instead.
//
// Neuter check: make blindPictures skip readTextInstead -- the request goes
// without the picture's text and the first check fails.
func TestReadFileOnAPictureGivesABlindModelItsText(t *testing.T) {
	standInOCR(t, []string{"Error: listen EADDRINUSE :::3000"}, nil)
	var mu sync.Mutex
	var bodies [][]byte
	step := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"image_url"`)) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"this model does not support image input"}}`))
			return
		}
		mu.Lock()
		bodies = append(bodies, body)
		lines := textSSE("Port 3000 is taken.")
		if step == 0 {
			lines = toolCallSSE("c1", "builtin__read_file", `{"path":"shot.png"}`)
		}
		step++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		for _, l := range lines {
			_, _ = w.Write([]byte(l + "\n\n"))
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { noVisionModels.Delete(noVisionKey(srv.URL, "m")) })

	s := loopServer(t, srv.URL, readFileAllowed)
	writePicture(t, s, "shot.png")
	res, _, err := runLoop(t, s)
	if err != nil || !strings.Contains(res.FinalText, "Port 3000 is taken.") {
		t.Fatalf("the turn was not answered: %q, %v", res.FinalText, err)
	}
	mu.Lock()
	defer mu.Unlock()
	last := bodies[len(bodies)-1]
	if !bytes.Contains(last, []byte("EADDRINUSE :::3000")) {
		t.Errorf("the blind model was not given the picture's text:\n%s", last)
	}
	if bytes.Contains(last, []byte(`"image_url"`)) {
		t.Error("the blind model was sent the picture")
	}
}

// toolResultText is the text of the last tool result in a request body.
func toolResultText(t *testing.T, body []byte) string {
	t.Helper()
	msgs := wireMessages(t, body)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "tool" {
			var s string
			if err := json.Unmarshal(msgs[i].Content, &s); err != nil {
				t.Fatalf("the tool result is not text: %s", msgs[i].Content)
			}
			return s
		}
	}
	t.Fatal("no tool result in the request")
	return ""
}

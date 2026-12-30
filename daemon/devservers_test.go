package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mochiii/protocol"
)

func askDevServers(t *testing.T, s *Server, req protocol.DevServersRequest) protocol.DevServersResponse {
	t.Helper()
	req.DevServers = true
	raw, _ := json.Marshal(req)
	if !isDevServersRequest(raw) {
		t.Fatalf("not recognised as a DevServersRequest: %s", raw)
	}
	var out bytes.Buffer
	s.handleConnectOrMCP(context.Background(), json.NewEncoder(&out), raw, protocol.ConnectRequest{})
	var resp protocol.DevServersResponse
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("answer %q: %v", out.String(), err)
	}
	return resp
}

// THE PERSON SEES, RESTARTS AND STOPS WHAT THE AGENT STARTED (devservers.go).
// A restart is the same server: its id, its port, its first start.
//
// Neuter checks: have restartBackground skip the stop; have it use set.add.
func TestAPersonListsRestartsAndStopsAServer(t *testing.T) {
	s := bgServer(t)
	if resp := askDevServers(t, s, protocol.DevServersRequest{}); resp.Servers == nil || len(resp.Servers) != 0 || resp.Error != "" {
		t.Fatalf("with nothing started: %+v", resp)
	}
	port := freeTestPort(t)
	startBg(t, s, &proposalSink{clientPID: 0}, map[string]any{"command": serveLine(t), "port": port})
	first := askDevServers(t, s, protocol.DevServersRequest{Action: protocol.DevServersList}).Servers
	if len(first) != 1 || !first[0].Running || first[0].ID != "s1" || first[0].URL != fmt.Sprintf("http://localhost:%d/", port) {
		t.Fatalf("listed %+v", first)
	}
	before := s.background.procNamed("s1")
	again := askDevServers(t, s, protocol.DevServersRequest{Action: protocol.DevServersRestart, ID: "s1"})
	if again.Error != "" || len(again.Servers) != 1 {
		t.Fatalf("restart: %+v", again)
	}
	if got := again.Servers[0]; !got.Running || got.ID != "s1" || got.URL != first[0].URL || got.StartedMS != first[0].StartedMS {
		t.Errorf("after a restart %+v, was %+v", got, first[0])
	}
	if before.running() || s.background.procNamed("s1") == before || !answers(port) {
		t.Error("the restart did not replace the process that was running")
	}
	if resp := askDevServers(t, s, protocol.DevServersRequest{Action: protocol.DevServersStop, ID: "s9"}); resp.Error == "" {
		t.Error("stopping a server that does not exist said nothing")
	}
	stopped := askDevServers(t, s, protocol.DevServersRequest{Action: protocol.DevServersStop, ID: "all"}).Servers
	if len(stopped) != 1 || stopped[0].Running || !stopped[0].Stopped || answers(port) {
		t.Errorf("after stop all: %+v, port answers: %v", stopped, answers(port))
	}
	// One that ended is started again by a restart, and not where another
	// program took its port meanwhile.
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Skipf("the port was taken: %v", err)
	}
	if resp := askDevServers(t, s, protocol.DevServersRequest{Action: protocol.DevServersRestart, ID: "s1"}); !strings.Contains(resp.Error, "another program is using port") {
		t.Errorf("a restart onto a taken port said %q", resp.Error)
	}
	_ = ln.Close()
	if resp := askDevServers(t, s, protocol.DevServersRequest{Action: protocol.DevServersRestart, ID: "s1"}); resp.Error != "" || !resp.Servers[0].Running {
		t.Errorf("a restart of a stopped server: %+v", resp)
	}
}

// A swarm worker's server is not restarted for the person: the worker holds
// the process it started, and would leave the new one running.
func TestASwarmWorkersServerIsNotRestarted(t *testing.T) {
	s := bgServer(t)
	startBg(t, s, nil, map[string]any{"command": serveLine(t), "port": freeTestPort(t)})
	s.background.procNamed("s1").agent = true
	resp := askDevServers(t, s, protocol.DevServersRequest{Action: protocol.DevServersRestart, ID: "s1"})
	if !strings.Contains(resp.Error, "swarm worker") || !resp.Servers[0].Agent {
		t.Errorf("%+v", resp)
	}
}

// ONLY A PAGE IS OPENED BY ITSELF: an API, an error and a port that does not
// speak HTTP have none. A page that signs in elsewhere is one.
func TestWhetherAServerHasAPage(t *testing.T) {
	serve := func(h http.HandlerFunc) string {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv.URL
	}
	typed := func(ctype string, status int) string {
		return serve(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", ctype)
			w.WriteHeader(status)
		})
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	for name, c := range map[string]struct {
		url            string
		page, answered bool
	}{
		"a page":        {typed("text/html; charset=utf-8", 200), true, true},
		"an API":        {typed("application/json", 200), false, true},
		"a missing one": {typed("text/html", 404), false, true},
		"a sign-in elsewhere": {serve(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://login.example/", http.StatusFound)
		}), true, true},
		"not HTTP": {"http://" + ln.Addr().String(), false, false},
	} {
		if page, answered := servesPage(context.Background(), c.url); page != c.page || answered != c.answered {
			t.Errorf("%s: page %v answered %v, want %v %v", name, page, answered, c.page, c.answered)
		}
	}
}

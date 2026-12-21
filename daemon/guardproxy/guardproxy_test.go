package guardproxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func anyHost(string) bool { return true }

// refusePrivate stands in for the daemon's guarded dialler, whose own rules are
// tested beside it.
func refusePrivate(ctx context.Context, network, addr string) (net.Conn, error) {
	return nil, errors.New("refused")
}

func dialTo(srv *httptest.Server) DialFunc {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
}

func proxyFor(t *testing.T, dial DialFunc, allow func(string) bool) (*Proxy, *http.Client) {
	t.Helper()
	p, err := Start(dial, allow)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	tr := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: p.Addr()})}
	t.Cleanup(tr.CloseIdleConnections)
	return p, &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

func TestProxyReachesNothingTheDiallerRefuses(t *testing.T) {
	var hits atomic.Int32
	private := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer private.Close()
	port := private.Listener.Addr().(*net.TCPAddr).Port
	p, client := proxyFor(t, refusePrivate, anyHost)

	for _, host := range []string{"127.0.0.1", "localhost", "[::ffff:127.0.0.1]"} {
		resp, err := client.Get(fmt.Sprintf("http://%s:%d/", host, port))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Errorf("plain request to %s: HTTP %d", host, resp.StatusCode)
		}
		if status := connectThrough(t, p.Addr(), fmt.Sprintf("%s:%d", host, port)); status < 400 {
			t.Errorf("tunnel to %s: HTTP %d", host, status)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("the private service got %d requests", hits.Load())
	}
}

func connectThrough(t *testing.T, proxy, target string) int {
	t.Helper()
	c, err := net.Dial("tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestProxyPassesPagesThrough(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Connection") != "" {
			t.Error("a header meant for the proxy reached the site")
		}
		w.Header().Set("X-Site", "yes")
		_, _ = io.WriteString(w, "hello "+r.URL.Path)
	}))
	defer site.Close()
	dial := dialTo(site)
	p, client := proxyFor(t, dial, func(host string) bool { return host == "page.example" })

	req, _ := http.NewRequest(http.MethodGet, "http://page.example/a", nil)
	req.Header.Set("Proxy-Connection", "keep-alive")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "hello /a" || resp.Header.Get("X-Site") != "yes" {
		t.Errorf("got %q", body)
	}
	if status := connectThrough(t, p.Addr(), "page.example:80"); status != http.StatusOK {
		t.Errorf("tunnel: HTTP %d", status)
	}
	if status := connectThrough(t, p.Addr(), "other.example:443"); status != http.StatusForbidden {
		t.Errorf("a host outside allow_hosts: HTTP %d", status)
	}
}

func TestProxyStopsAnEndlessPage(t *testing.T) {
	endless := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for block := make([]byte, 1<<20); ; {
			if _, err := w.Write(block); err != nil {
				return
			}
		}
	}))
	defer endless.Close()
	_, client := proxyFor(t, dialTo(endless), anyHost)
	resp, err := client.Get("http://page.example/")
	if err != nil {
		t.Fatal(err)
	}
	n, _ := io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if n > MaxTraffic+1<<20 {
		t.Errorf("%d bytes came through", n)
	}
}

// A tunnel left open by the page ends with the proxy.
func TestProxyCloseEndsOpenTunnels(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer site.Close()
	p, err := Start(dialTo(site), anyHost)
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp", p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = io.WriteString(c, "CONNECT page.example:443 HTTP/1.1\r\nHost: page.example:443\r\n\r\n")
	in := bufio.NewReader(c)
	if line, _ := in.ReadString('\n'); line != "HTTP/1.1 200 Connection established\r\n" {
		t.Fatalf("tunnel: %q", line)
	}
	closed := make(chan struct{})
	go func() { p.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waits for a tunnel nobody ends")
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, in); errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		t.Error("the tunnel is still open")
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

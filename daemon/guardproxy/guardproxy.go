// Package guardproxy is a browser's only way out (daemon/webbrowser.go): a
// proxy on this computer, alive for one page, that applies to everything the
// page asks for what web_fetch applies to itself. The caller's dialler looks
// names up and checks the address as it connects, so an answer that changes
// between the two gains nothing.
//
// A package of its own, with no read or file of the daemon's in reach: the
// daemon's call-graph tests match names alone, and an http.Server's Serve is
// not the daemon's.
package guardproxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// MaxTraffic bounds what one page may move in total: text pages need a
// few megabytes, a video never ends.
const MaxTraffic = 40 << 20

// DialFunc is net.Dialer.DialContext's shape.
type DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// Proxy is one running proxy.
type Proxy struct {
	dial  DialFunc
	allow func(host string) bool

	listener net.Listener
	server   *http.Server
	out      *http.Transport
	ctx      context.Context
	cancel   context.CancelFunc
	tunnels  sync.WaitGroup
	moved    atomic.Int64
}

// Start listens on this computer. allow is asked about every host by name,
// dial about the address behind it.
func Start(dial DialFunc, allow func(host string) bool) (*Proxy, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{dial: dial, allow: allow, listener: l}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.out = &http.Transport{DialContext: dial, Proxy: nil, TLSHandshakeTimeout: 10 * time.Second, DisableCompression: true}
	p.server = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = p.server.Serve(l) }()
	return p, nil
}

// Addr is the host:port to give the browser.
func (p *Proxy) Addr() string { return p.listener.Addr().String() }

// Close ends every connection and waits for them.
func (p *Proxy) Close() {
	p.cancel()
	_ = p.server.Close()
	p.out.CloseIdleConnections()
	p.tunnels.Wait()
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.URL.Hostname()
	if r.Method == http.MethodConnect {
		host, _, _ = net.SplitHostPort(r.Host)
	}
	if host == "" || !p.allow(host) {
		http.Error(w, "", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" {
		http.Error(w, "", http.StatusBadRequest)
		return
	}
	req := r.Clone(r.Context())
	req.RequestURI = ""
	for _, h := range []string{"Proxy-Connection", "Proxy-Authorization", "Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		req.Header.Del(h)
	}
	resp, err := p.out.RoundTrip(req)
	if err != nil {
		http.Error(w, "", http.StatusBadGateway) // refused or failed: the page is not told which
		return
	}
	defer func() { _ = resp.Body.Close() }()
	for _, h := range []string{"Connection", "Keep-Alive", "Transfer-Encoding", "Upgrade"} {
		resp.Header.Del(h)
	}
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, p.counted(resp.Body))
}

// tunnel carries one https (or WebSocket) connection.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	far, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, "", http.StatusBadGateway) // refused or failed: the page is not told which
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		_ = far.Close()
		return
	}
	// Counted before the connection leaves the server's care, so close waits.
	p.tunnels.Add(1)
	defer p.tunnels.Done()
	near, buffered, err := hijacker.Hijack()
	if err != nil {
		_ = far.Close()
		return
	}
	stop := context.AfterFunc(p.ctx, func() { _, _ = near.Close(), far.Close() })
	defer stop()
	if _, err := near.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		_, _ = near.Close(), far.Close()
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(far, p.counted(buffered.Reader))
		_, _ = near.Close(), far.Close()
	}()
	_, _ = io.Copy(near, p.counted(far))
	_, _ = near.Close(), far.Close()
	<-done
}

func (p *Proxy) counted(r io.Reader) io.Reader { return &countedReader{r: r, moved: &p.moved} }

type countedReader struct {
	r     io.Reader
	moved *atomic.Int64
}

func (c *countedReader) Read(b []byte) (int, error) {
	if c.moved.Load() > MaxTraffic {
		return 0, io.ErrUnexpectedEOF
	}
	n, err := c.r.Read(b)
	c.moved.Add(int64(n))
	return n, err
}

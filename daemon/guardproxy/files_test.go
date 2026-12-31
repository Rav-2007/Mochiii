package guardproxy

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// THE STAND-IN SERVES ITS FOLDER AS IT IS NOW, TO THIS COMPUTER ONLY, UNTIL
// STOPPED. An edit made after it started is in the page; the folder beside its
// own is not; the network cannot reach it; stop frees the port.
//
// Neuter checks: listen on ":0"; serve filepath.Dir(dir); drop the srv.Close.
func TestFilesServesOneFolderToThisComputerUntilStopped(t *testing.T) {
	top := t.TempDir()
	dir := filepath.Join(top, "site")
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "page.html"), "first")
	write(filepath.Join(top, "private.txt"), "not served")

	port, stop, err := Files(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	at := func(host string) string { return net.JoinHostPort(host, strconv.Itoa(port)) }
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := client.Get("http://" + at("127.0.0.1") + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}

	for _, text := range []string{"first", "edited since"} {
		write(filepath.Join(dir, "page.html"), text)
		if status, body := get("/page.html"); status != http.StatusOK || body != text {
			t.Errorf("page.html: HTTP %d %q, want %q", status, body, text)
		}
	}
	for _, path := range []string{"/private.txt", "/../private.txt", "/%2e%2e/private.txt", "/missing.css"} {
		if status, body := get(path); status == http.StatusOK {
			t.Errorf("%s was served: %q", path, body)
		}
	}

	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		ip, ok := a.(*net.IPNet)
		if !ok || ip.IP.IsLoopback() || ip.IP.To4() == nil {
			continue
		}
		if c, err := net.DialTimeout("tcp", at(ip.IP.String()), 2*time.Second); err == nil {
			_ = c.Close()
			t.Errorf("another computer can reach it at %s", at(ip.IP.String()))
		}
	}

	stop()
	if c, err := net.DialTimeout("tcp", at("127.0.0.1"), 2*time.Second); err == nil {
		_ = c.Close()
		t.Error("it still answers after stop")
	}
}

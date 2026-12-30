package guardproxy

import (
	"net"
	"net/http"
	"time"
)

// Files serves the files of dir on a free port of this computer until stop is
// called: what stands in for a plain file server while a page is checked with
// edits that are not in the project yet (daemon/pagecheck.go). Here for the
// reason the proxy is.
func Files(dir string) (port int, stop func(), err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, nil, err
	}
	srv := &http.Server{Handler: http.FileServer(http.Dir(dir)), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	return l.Addr().(*net.TCPAddr).Port, func() { _ = srv.Close() }, nil
}

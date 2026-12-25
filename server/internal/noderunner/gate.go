package noderunner

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

// Gate retries only connection establishment. Once connected, a request may
// have executed, so neither transport errors nor HTTP errors are replayed.
func newGateForwarder(socket string) (*http.Server, string, error) {
	ln, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialRunnerGate(ctx, socket, nil)
	}}
	proxy := &httputil.ReverseProxy{Transport: transport, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme = "http"
			p.Out.URL.Host = "runner-gate"
			p.Out.Host = "runner-gate"
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "gate unavailable", http.StatusServiceUnavailable)
		},
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = http.NewResponseController(w).EnableFullDuplex()
			proxy.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 30 * time.Second,
	}
	srv.RegisterOnShutdown(transport.CloseIdleConnections)
	go func() { _ = srv.Serve(ln) }()
	return srv, "http://" + ln.Addr().String(), nil
}

func dialRunnerGate(ctx context.Context, socket string, retry func()) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		c, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
		if err == nil {
			return c, nil
		}
		if retry != nil {
			retry()
		}
		// Every failed Dial sent zero request bytes.
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

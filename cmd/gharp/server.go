package main

import (
	"net/http"
	"time"

	"github.com/muhac/actions-runner-pool/internal/github"
)

// newHTTPServer bounds every phase of a connection. /github/webhook
// reads up to 1 MiB before it can check a signature, so without a read
// timeout any client could park connections there by trickling a body.
func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// Covers the handler as well as the write, and the setup
		// callback spends up to github.RequestTimeout waiting on GitHub.
		WriteTimeout: github.RequestTimeout + 30*time.Second,
		IdleTimeout:  120 * time.Second,
	}
}

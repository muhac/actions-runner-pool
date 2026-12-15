package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/muhac/actions-runner-pool/internal/github"
)

func TestNewHTTPServer_EveryPhaseHasATimeout(t *testing.T) {
	srv := newHTTPServer(":0", http.NotFoundHandler())

	for name, d := range map[string]time.Duration{
		"ReadHeaderTimeout": srv.ReadHeaderTimeout,
		"ReadTimeout":       srv.ReadTimeout,
		"WriteTimeout":      srv.WriteTimeout,
		"IdleTimeout":       srv.IdleTimeout,
	} {
		if d <= 0 {
			t.Errorf("%s is unset: a client could hold a connection open forever in that phase", name)
		}
	}
	// The setup callback waits on GitHub before it writes anything.
	if srv.WriteTimeout <= github.RequestTimeout {
		t.Errorf("WriteTimeout %v must exceed the GitHub request timeout %v", srv.WriteTimeout, github.RequestTimeout)
	}
}

// Package main serves the embedded dashboard for Playwright. Tests intercept
// API calls with page.route.
package main

import (
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/muhac/actions-runner-pool/internal/config"
	"github.com/muhac/actions-runner-pool/internal/httpapi/handlers"
)

func main() {
	port := "18080"
	if p := os.Getenv("PORT"); p != "" {
		port = p
	}

	mux := http.NewServeMux()

	// Rendering write controls requires both the flag and a nonempty token.
	dashboard := &handlers.DashboardHandler{Cfg: &config.Config{AllowAdminEdit: true, AdminToken: "devserver"}}
	mux.HandleFunc("GET /{$}", dashboard.Get)
	mux.Handle("GET /css/", handlers.CSSHandler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, "ok"); err != nil {
			log.Printf("write healthz response: %v", err)
		}
	})

	addr := "127.0.0.1:" + port
	log.Printf("devserver listening on http://%s", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatal(err)
	}
}

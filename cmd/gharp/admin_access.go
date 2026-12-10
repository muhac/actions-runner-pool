package main

import (
	"log/slog"

	"github.com/muhac/actions-runner-pool/internal/config"
)

// logAdminAccess says at startup what an empty ADMIN_TOKEN means. gharp
// has to be reachable from GitHub to receive webhooks, so "no token" is
// usually "readable from the internet", and nothing else tells the
// operator that.
func logAdminAccess(log *slog.Logger, cfg *config.Config) {
	if cfg.AdminToken != "" {
		return
	}
	log.Info("ADMIN_TOKEN is not set: job data is readable by anyone who can reach this server",
		"endpoints", "/jobs /jobs/{id} /stats /metrics",
		"hint", "set ADMIN_TOKEN to require a bearer token")
	if cfg.AdminEditNeedsToken() {
		log.Error("ALLOW_ADMIN_EDIT=true is ignored while ADMIN_TOKEN is not set: retry, cancel and credential rotation stay disabled",
			"hint", "set ADMIN_TOKEN to enable admin writes")
	}
}

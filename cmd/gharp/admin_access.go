package main

import (
	"log/slog"

	"github.com/muhac/actions-runner-pool/internal/config"
)

// A public webhook route may expose the read APIs on the same host.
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

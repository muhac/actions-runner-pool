package handlers

import (
	"log/slog"
	"net/http"

	"github.com/muhac/actions-runner-pool/internal/config"
)

type DashboardHandler struct {
	// Cfg is consulted only for the surface flags the template renders
	// into the page. It may be nil in tests; when nil, the template
	// renders as if writes are disabled — the safer default.
	Cfg *config.Config
	Log *slog.Logger
}

// dashboardData is the data passed to the dashboard template. New
// flags should be added here rather than read from globals so the
// rendered HTML stays a pure function of Cfg.
type dashboardData struct {
	// AllowAdminEdit is whether writes actually work, which takes
	// ADMIN_TOKEN as well as the flag.
	AllowAdminEdit bool
	// AdminTokenMissing picks the banner that names ADMIN_TOKEN as the
	// reason the page is read-only.
	AdminTokenMissing bool
}

func (h *DashboardHandler) Get(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	data := dashboardData{
		AllowAdminEdit:    h.Cfg.AdminWritesEnabled(),
		AdminTokenMissing: h.Cfg.AdminEditNeedsToken(),
	}
	if err := dashboardTmpl.Execute(w, data); err != nil {
		if h.Log != nil {
			h.Log.Error("render dashboard template", "error", err)
		}
	}
}

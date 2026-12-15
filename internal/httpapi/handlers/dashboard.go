package handlers

import (
	"log/slog"
	"net/http"

	"github.com/muhac/actions-runner-pool/internal/config"
)

type DashboardHandler struct {
	Cfg *config.Config
	Log *slog.Logger
}

type dashboardData struct {
	// AllowAdminEdit reflects both the write flag and token configuration.
	AllowAdminEdit    bool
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

package handlers

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/muhac/actions-runner-pool/internal/config"
	"github.com/muhac/actions-runner-pool/internal/github"
	"github.com/muhac/actions-runner-pool/internal/store"
)

type codeConverter interface {
	ConvertCode(ctx context.Context, code string) (*github.AppCredentials, error)
}

// CallbackHandler exchanges the GitHub App manifest code for credentials.
type CallbackHandler struct {
	Cfg    *config.Config
	Store  store.Store
	GitHub codeConverter
	States *SetupStates
	Log    *slog.Logger
}

// Get verifies the setup state before exchanging the code.
func (h *CallbackHandler) Get(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	if state == "" || code == "" {
		http.Error(w, "missing state or code query param", http.StatusBadRequest)
		return
	}

	// Refuse replacement before spending a single-use manifest code.
	existing, err := h.Store.GetAppConfig(r.Context())
	if err != nil {
		h.logError("load app config", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if existing != nil && existing.BaseURL == h.Cfg.BaseURL {
		h.refuseConfigured(w)
		return
	}

	ck, err := r.Cookie(stateCookie)
	if err != nil || ck.Value == "" {
		http.Error(w, "missing state cookie", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(state), []byte(ck.Value)) != 1 {
		http.Error(w, "state mismatch", http.StatusBadRequest)
		return
	}
	// The caller supplies both cookie and query. Only the signature proves issuance.
	if !h.States.Valid(state) {
		http.Error(w, "unknown or expired state; restart from /setup", http.StatusBadRequest)
		return
	}

	creds, err := h.GitHub.ConvertCode(r.Context(), code)
	if err != nil {
		h.logError("convert manifest code", err)
		http.Error(w, "manifest conversion failed", http.StatusInternalServerError)
		return
	}
	if creds == nil {
		h.logError("convert manifest code", errors.New("nil credentials"))
		http.Error(w, "manifest conversion failed", http.StatusInternalServerError)
		return
	}

	if err := h.Store.SaveAppConfig(r.Context(), &store.AppConfig{
		AppID:         creds.AppID,
		Slug:          creds.Slug,
		WebhookSecret: creds.WebhookSecret,
		PEM:           creds.PEM,
		ClientID:      creds.ClientID,
		ClientSecret:  creds.ClientSecret,
		BaseURL:       h.Cfg.BaseURL,
	}); err != nil {
		if errors.Is(err, store.ErrAppConfigExists) {
			h.refuseConfigured(w)
			return
		}
		h.logError("persist app config", err)
		http.Error(w, "failed to persist app config", http.StatusInternalServerError)
		return
	}
	if h.Log != nil {
		if existing != nil {
			h.Log.Warn("github app replaced after BASE_URL change",
				"app_id", creds.AppID, "slug", creds.Slug,
				"previous_app_id", existing.AppID, "previous_slug", existing.Slug,
				"previous_base_url", existing.BaseURL)
		} else {
			h.Log.Info("github app stored", "app_id", creds.AppID, "slug", creds.Slug)
		}
	}

	// Keep the cookie until setup succeeds so transient failures can be retried.
	http.SetCookie(w, &http.Cookie{
		Name:     stateCookie,
		Value:    "",
		Path:     "/github/app/callback",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   strings.HasPrefix(h.Cfg.BaseURL, "https://"),
	})

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := setupDoneTmpl.Execute(w, struct {
		Slug        string
		SettingsURL string
		InstallURL  string
	}{
		Slug:        creds.Slug,
		SettingsURL: "https://github.com/settings/apps/" + creds.Slug,
		InstallURL:  "https://github.com/apps/" + creds.Slug + "/installations/new",
	}); err != nil {
		h.logError("render setup_done template", err)
	}
}

func (h *CallbackHandler) refuseConfigured(w http.ResponseWriter) {
	if h.Log != nil {
		h.Log.Warn("setup callback refused: a github app is already configured")
	}
	http.Error(w, "a GitHub App is already configured; see /setup", http.StatusConflict)
}

func (h *CallbackHandler) logError(msg string, err error) {
	if h.Log != nil {
		h.Log.Error(msg, "error", err)
	}
}

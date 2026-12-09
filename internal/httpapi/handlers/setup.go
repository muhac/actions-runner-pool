package handlers

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/muhac/actions-runner-pool/internal/config"
	"github.com/muhac/actions-runner-pool/internal/github"
	"github.com/muhac/actions-runner-pool/internal/store"
)

//go:embed templates/*.html templates/css/*.css
var templatesFS embed.FS

var (
	dashboardTmpl   = template.Must(template.ParseFS(templatesFS, "templates/dashboard.html"))
	setupTmpl       = template.Must(template.ParseFS(templatesFS, "templates/setup.html"))
	setupDoneTmpl   = template.Must(template.ParseFS(templatesFS, "templates/setup_done.html"))
	setupLockedTmpl = template.Must(template.ParseFS(templatesFS, "templates/setup_locked.html"))
)

const (
	stateCookie    = "gharp_state"
	stateCookieTTL = 10 * time.Minute
)

// SetupHandler manages the app installation setup flow.
type SetupHandler struct {
	Cfg   *config.Config
	Store store.Store
	// States must be the instance the CallbackHandler verifies with.
	States *SetupStates
	Log    *slog.Logger
}

// Get renders the setup page or completion page depending on installation state.
// If app_config exists and BaseURL matches, renders the done page with install link.
// Otherwise renders the manifest creation form, but only for a request that
// carries the setup token from the startup log; anyone else gets the locked page.
func (h *SetupHandler) Get(w http.ResponseWriter, r *http.Request) {
	existing, err := h.Store.GetAppConfig(r.Context())
	if err != nil {
		h.logError("load app config", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	if existing != nil && existing.BaseURL == h.Cfg.BaseURL {
		h.renderDone(w, existing.Slug)
		return
	}

	// From here on the page starts a flow that ends with an App being
	// stored, or replaced after a BASE_URL change. The route itself has no
	// authentication, so the token is what limits that to the operator.
	if !h.tokenMatches(r.URL.Query().Get("token")) {
		h.renderLocked(w)
		return
	}
	// The URL of this page carries the token: keep it out of caches and
	// out of the Referer sent along with the form post to GitHub.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	state, err := h.States.Issue()
	if err != nil {
		h.logError("generate state", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     stateCookie,
		Value:    state,
		Path:     "/github/app/callback",
		HttpOnly: true,
		Secure:   strings.HasPrefix(h.Cfg.BaseURL, "https://"),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(stateCookieTTL.Seconds()),
	})

	manifestJSON, err := json.Marshal(github.BuildManifest(h.Cfg.BaseURL))
	if err != nil {
		h.logError("marshal manifest", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := setupTmpl.Execute(w, struct {
		BaseURL      string
		State        string
		ManifestJSON string
	}{
		BaseURL:      h.Cfg.BaseURL,
		State:        state,
		ManifestJSON: string(manifestJSON),
	}); err != nil {
		h.logError("render setup template", err)
	}
}

// tokenMatches reports whether got is the configured setup token. An
// unset token matches nothing, so a handler wired without one is locked.
func (h *SetupHandler) tokenMatches(got string) bool {
	want := h.Cfg.SetupToken
	if want == "" || got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (h *SetupHandler) renderLocked(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	if err := setupLockedTmpl.Execute(w, struct{ BaseURL string }{h.Cfg.BaseURL}); err != nil {
		h.logError("render setup_locked template", err)
	}
}

func (h *SetupHandler) renderDone(w http.ResponseWriter, slug string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := setupDoneTmpl.Execute(w, struct {
		Slug        string
		SettingsURL string
		InstallURL  string
	}{
		Slug:        slug,
		SettingsURL: "https://github.com/settings/apps/" + slug,
		InstallURL:  "https://github.com/apps/" + slug + "/installations/new",
	}); err != nil {
		h.logError("render setup_done template", err)
	}
}

func (h *SetupHandler) logError(msg string, err error) {
	if h.Log != nil {
		h.Log.Error(msg, "error", err)
	}
}

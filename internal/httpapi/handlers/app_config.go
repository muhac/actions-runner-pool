package handlers

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/golang-jwt/jwt/v5"

	"github.com/muhac/actions-runner-pool/internal/config"
	"github.com/muhac/actions-runner-pool/internal/store"
)

const minWebhookSecretLength = 16

const appConfigBodyLimit = 64 * 1024

// AppConfigHandler rotates stored GitHub App credentials.
type AppConfigHandler struct {
	Cfg   *config.Config
	Store store.Store
	Log   *slog.Logger
}

// Pointers distinguish omitted fields from invalid empty strings.
type patchRequest struct {
	WebhookSecret *string `json:"webhook_secret,omitempty"`
	PEM           *string `json:"pem,omitempty"`
	ClientSecret  *string `json:"client_secret,omitempty"`
}

type patchResponse struct {
	Rotated                  []string `json:"rotated"`
	WebhookSecretFingerprint string   `json:"webhook_secret_fingerprint"`
	PEMFingerprint           string   `json:"pem_fingerprint"`
	ClientSecretFingerprint  string   `json:"client_secret_fingerprint"`
}

// Patch updates credentials independently. An error on a later field
// does not roll back earlier writes.
func (h *AppConfigHandler) Patch(w http.ResponseWriter, r *http.Request) {
	if status := adminWriteDenied(h.Cfg, r.Header.Get("Authorization")); status != 0 {
		writeAdminAuthError(w, h.Cfg, status)
		return
	}

	ct := r.Header.Get("Content-Type")
	if mt := strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]); !strings.EqualFold(mt, "application/json") {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return
	}

	body := http.MaxBytesReader(w, r.Body, appConfigBodyLimit)
	defer func() { _ = body.Close() }()
	var req patchRequest
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		if errors.Is(err, io.EOF) {
			http.Error(w, "request body must be JSON object", http.StatusBadRequest)
			return
		}
		http.Error(w, "decode body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.WebhookSecret == nil && req.PEM == nil && req.ClientSecret == nil {
		http.Error(w, "no rotatable fields provided; supply at least one of webhook_secret, pem, client_secret", http.StatusBadRequest)
		return
	}

	existing, err := h.Store.GetAppConfig(r.Context())
	if err != nil {
		h.logError("get app config", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if existing == nil {
		http.Error(w, "app_config is not set; run /setup first", http.StatusConflict)
		return
	}

	// Single-column updates prevent concurrent rotations of different fields
	// from overwriting each other. No-op checks use the initial snapshot.
	rotated := make([]string, 0, 3)
	finalWebhookSecret := []byte(existing.WebhookSecret)
	finalPEM := existing.PEM
	finalClientSecret := []byte(existing.ClientSecret)

	if req.WebhookSecret != nil {
		v := strings.TrimSpace(*req.WebhookSecret)
		if len(v) < minWebhookSecretLength {
			http.Error(w, fmt.Sprintf("webhook_secret must be at least %d chars after trim", minWebhookSecretLength), http.StatusBadRequest)
			return
		}
		if v != existing.WebhookSecret {
			if err := h.Store.UpdateAppConfigWebhookSecret(r.Context(), v); err != nil {
				h.handleUpdateErr(w, "update webhook_secret", err)
				return
			}
			rotated = append(rotated, "webhook_secret")
			finalWebhookSecret = []byte(v)
		}
	}

	if req.PEM != nil {
		if strings.TrimSpace(*req.PEM) == "" {
			http.Error(w, "pem must not be empty", http.StatusBadRequest)
			return
		}
		newKey, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(*req.PEM))
		if err != nil {
			http.Error(w, "pem parse failed: "+err.Error(), http.StatusBadRequest)
			return
		}
		// Compare key material so changes in PEM line endings are a no-op.
		newDER := x509.MarshalPKCS1PrivateKey(newKey)
		var existingDER []byte
		if oldKey, parseErr := jwt.ParseRSAPrivateKeyFromPEM(existing.PEM); parseErr == nil {
			existingDER = x509.MarshalPKCS1PrivateKey(oldKey)
		}
		if !bytes.Equal(newDER, existingDER) {
			newPEM := []byte(*req.PEM)
			if err := h.Store.UpdateAppConfigPEM(r.Context(), newPEM); err != nil {
				h.handleUpdateErr(w, "update pem", err)
				return
			}
			rotated = append(rotated, "pem")
			finalPEM = newPEM
		}
	}

	if req.ClientSecret != nil {
		v := strings.TrimSpace(*req.ClientSecret)
		if v == "" {
			http.Error(w, "client_secret must not be empty", http.StatusBadRequest)
			return
		}
		if v != existing.ClientSecret {
			if err := h.Store.UpdateAppConfigClientSecret(r.Context(), v); err != nil {
				h.handleUpdateErr(w, "update client_secret", err)
				return
			}
			rotated = append(rotated, "client_secret")
			finalClientSecret = []byte(v)
		}
	}

	// Include successful no-ops in the audit log without exposing values.
	h.logInfo("admin/app-config patch", "fields", rotated)

	writeJSON(w, patchResponse{
		Rotated:                  rotated,
		WebhookSecretFingerprint: fingerprint(finalWebhookSecret),
		PEMFingerprint:           fingerprint(finalPEM),
		ClientSecretFingerprint:  fingerprint(finalClientSecret),
	})
}

func (h *AppConfigHandler) handleUpdateErr(w http.ResponseWriter, op string, err error) {
	if errors.Is(err, store.ErrNoAppConfig) {
		http.Error(w, "app_config is not set; run /setup first", http.StatusConflict)
		return
	}
	h.logError(op, err)
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

// fingerprint identifies a stored value without returning the secret.
func fingerprint(v []byte) string {
	if len(v) == 0 {
		return ""
	}
	sum := sha256.Sum256(v)
	return "sha256:" + hex.EncodeToString(sum[:6])
}

func (h *AppConfigHandler) logError(msg string, err error) {
	if h.Log != nil {
		h.Log.Error(msg, "error", err)
	}
}

func (h *AppConfigHandler) logInfo(msg string, args ...any) {
	if h.Log != nil {
		h.Log.Info(msg, args...)
	}
}

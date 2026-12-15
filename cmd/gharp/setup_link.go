package main

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"

	"github.com/muhac/actions-runner-pool/internal/store"
)

const setupTokenPlaceholder = "<SETUP_TOKEN>"

func newSetupToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Keep this condition in sync with the manifest form in SetupHandler.Get.
func setupLink(existing *store.AppConfig, baseURL, token string) string {
	if existing != nil && existing.BaseURL == baseURL {
		return ""
	}
	return baseURL + "/setup?token=" + token
}

// Bypass LOG_LEVEL because this is the only copy of a generated setup link
// available to the operator.
func announceSetup(w io.Writer, msg, link string) {
	slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelWarn})).
		Warn(msg, "setup_link", link)
}

// Redact configured tokens because they remain valid across restarts.
func setupNotice(existing *store.AppConfig, baseURL, token string, fromEnv bool) (msg, link string) {
	if fromEnv {
		token = setupTokenPlaceholder
	}
	link = setupLink(existing, baseURL, token)
	switch {
	case link == "":
		return "", ""
	case fromEnv:
		return "setup required: open the setup link in your browser, with " + setupTokenPlaceholder + " replaced by the SETUP_TOKEN you configured", link
	default:
		return "setup required: open the setup link in your browser; it is valid until gharp restarts", link
	}
}

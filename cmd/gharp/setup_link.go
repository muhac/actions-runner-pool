package main

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/muhac/actions-runner-pool/internal/store"
)

const setupTokenPlaceholder = "<SETUP_TOKEN>"

// newSetupToken returns the per-process secret /setup requires before it
// starts a manifest flow when SETUP_TOKEN is unset: 128 random bits as hex.
func newSetupToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// setupLink returns the URL the operator has to open to create the GitHub
// App, or "" when an App is already stored for this base URL. The condition
// is the one /setup uses to decide whether to offer the manifest form.
func setupLink(existing *store.AppConfig, baseURL, token string) string {
	if existing != nil && existing.BaseURL == baseURL {
		return ""
	}
	return baseURL + "/setup?token=" + token
}

// setupNotice returns the startup log message and link telling the operator
// how to reach /setup, or two empty strings when no setup is needed. A token
// the operator configured is replaced by a placeholder: they already know
// it, and the log may be read by people who should not.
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

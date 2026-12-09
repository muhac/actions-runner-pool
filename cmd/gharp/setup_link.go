package main

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/muhac/actions-runner-pool/internal/store"
)

// newSetupToken returns the per-process secret /setup requires before it
// starts a manifest flow: 128 random bits as hex.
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

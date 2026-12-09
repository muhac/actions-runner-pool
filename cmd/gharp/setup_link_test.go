package main

import (
	"strings"
	"testing"

	"github.com/muhac/actions-runner-pool/internal/store"
)

func TestNewSetupToken_RandomAndURLSafe(t *testing.T) {
	a, err := newSetupToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := newSetupToken()
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("two tokens are equal: %q", a)
	}
	if len(a) < 32 {
		t.Fatalf("token %q carries less than 128 bits", a)
	}
	if strings.Trim(a, "0123456789abcdef") != "" {
		t.Fatalf("token %q is not plain hex; it has to survive being pasted into a URL", a)
	}
}

func TestSetupNotice_GeneratedTokenIsPrinted(t *testing.T) {
	msg, link := setupNotice(nil, "https://gharp.example.test", "abc123", false)
	if link != "https://gharp.example.test/setup?token=abc123" {
		t.Errorf("link = %q", link)
	}
	if !strings.Contains(msg, "restart") {
		t.Errorf("msg %q does not say the link dies with the process", msg)
	}
}

func TestSetupNotice_ConfiguredTokenStaysOutOfTheLog(t *testing.T) {
	const token = "operator-chosen-secret-0123456789abcdef"
	msg, link := setupNotice(nil, "https://gharp.example.test", token, true)
	if strings.Contains(msg, token) || strings.Contains(link, token) {
		t.Fatalf("configured token leaked: msg=%q link=%q", msg, link)
	}
	if link != "https://gharp.example.test/setup?token=<SETUP_TOKEN>" {
		t.Errorf("link = %q", link)
	}
	if !strings.Contains(msg, "SETUP_TOKEN") {
		t.Errorf("msg %q does not point at SETUP_TOKEN", msg)
	}
}

func TestSetupNotice_SilentOnceConfigured(t *testing.T) {
	const base = "https://gharp.example.test"
	existing := &store.AppConfig{Slug: "ok", BaseURL: base}
	for _, fromEnv := range []bool{false, true} {
		if msg, link := setupNotice(existing, base, "abc123", fromEnv); msg != "" || link != "" {
			t.Errorf("fromEnv=%v: msg=%q link=%q, want both empty", fromEnv, msg, link)
		}
	}
}

func TestSetupLink(t *testing.T) {
	const base, token = "https://gharp.example.test", "abc123"

	tests := []struct {
		name     string
		existing *store.AppConfig
		want     string
	}{
		{
			name:     "no app stored",
			existing: nil,
			want:     "https://gharp.example.test/setup?token=abc123",
		},
		{
			name:     "app stored for another base url",
			existing: &store.AppConfig{Slug: "old", BaseURL: "http://gharp.example.test"},
			want:     "https://gharp.example.test/setup?token=abc123",
		},
		{
			name:     "app stored for this base url",
			existing: &store.AppConfig{Slug: "ok", BaseURL: base},
			want:     "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := setupLink(tt.existing, base, token); got != tt.want {
				t.Errorf("setupLink = %q, want %q", got, tt.want)
			}
		})
	}
}

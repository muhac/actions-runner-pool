package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/muhac/actions-runner-pool/internal/config"
)

func adminAccessLog(cfg *config.Config) string {
	var buf bytes.Buffer
	logAdminAccess(slog.New(slog.NewTextHandler(&buf, nil)), cfg)
	return buf.String()
}

func TestLogAdminAccess_NoTokenNamesTheOpenEndpoints(t *testing.T) {
	got := adminAccessLog(&config.Config{})
	if strings.Count(got, "\n") != 1 {
		t.Fatalf("want exactly one line, got %q", got)
	}
	for _, want := range []string{"level=INFO", "ADMIN_TOKEN", "/jobs", "/stats", "/metrics"} {
		if !strings.Contains(got, want) {
			t.Errorf("notice %q does not mention %q", got, want)
		}
	}
}

func TestLogAdminAccess_EditFlagWithoutTokenIsAnError(t *testing.T) {
	got := adminAccessLog(&config.Config{AllowAdminEdit: true})
	var errLine string
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(line, "level=ERROR") {
			errLine = line
		}
	}
	if errLine == "" {
		t.Fatalf("no error line in %q", got)
	}
	for _, want := range []string{"ALLOW_ADMIN_EDIT", "ADMIN_TOKEN"} {
		if !strings.Contains(errLine, want) {
			t.Errorf("error line %q does not mention %q", errLine, want)
		}
	}
}

func TestLogAdminAccess_SilentWithToken(t *testing.T) {
	for _, edit := range []bool{false, true} {
		if got := adminAccessLog(&config.Config{AdminToken: "secret", AllowAdminEdit: edit}); got != "" {
			t.Errorf("AllowAdminEdit=%v: got %q, want nothing", edit, got)
		}
	}
}

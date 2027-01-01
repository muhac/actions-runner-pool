package config

import (
	"strings"
	"testing"
)

func TestLoadRunnerCredential(t *testing.T) {
	for _, tc := range []struct {
		name       string
		credential string
		group      string
		wantJIT    bool
		wantGroup  int64
		wantError  string
	}{
		{name: "registration", credential: "RUNNER_TOKEN={{.RegistrationToken}}", wantGroup: 1},
		{name: "JIT default group", credential: "RUNNER_JITCONFIG={{.JITConfig}}", wantJIT: true, wantGroup: 1},
		{name: "JIT custom group", credential: "RUNNER_JITCONFIG={{ .JITConfig }}", group: "42", wantJIT: true, wantGroup: 42},
		{name: "missing", wantError: "exactly one"},
		{name: "comment only", credential: "{{/* {{.JITConfig}} */}}", wantError: "exactly one"},
		{name: "literal only", credential: `{{ "{{.JITConfig}}" }}`, wantError: "exactly one"},
		{name: "both", credential: "{{.RegistrationToken}} {{.JITConfig}}", wantError: "exactly one"},
		{name: "both through pipeline", credential: `{{.RegistrationToken | printf "%s"}} {{.JITConfig}}`, wantError: "exactly one"},
		{name: "both through root variable", credential: "{{.JITConfig}} {{$.RegistrationToken}}", wantError: "exactly one"},
		{name: "unused definition", credential: `{{define "unused"}}{{.JITConfig}}{{end}}`, wantError: "exactly one"},
		{name: "used definition", credential: `{{define "cred"}}{{.JITConfig}}{{end}}{{template "cred" .}}`, wantJIT: true, wantGroup: 1},
		{name: "invalid template", credential: "{{.JITConfig", wantError: "invalid template"},
		{name: "invalid group", credential: "{{.JITConfig}}", group: "abc", wantError: "RUNNER_GROUP_ID"},
		{name: "nonpositive group", credential: "{{.JITConfig}}", group: "0", wantError: "RUNNER_GROUP_ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASE_URL", "https://example.test")
			t.Setenv("RUNNER_COMMAND", jsonStringArray(t, append([]string{"docker", "run", tc.credential}, requiredPlaceholders...)))
			t.Setenv("RUNNER_GROUP_ID", tc.group)
			cfg, err := Load()
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("Load error = %v, want %q", err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.RunnerUsesJITConfig != tc.wantJIT || cfg.RunnerGroupID != tc.wantGroup {
				t.Fatalf("JIT = %v, group = %d; want %v, %d", cfg.RunnerUsesJITConfig, cfg.RunnerGroupID, tc.wantJIT, tc.wantGroup)
			}
		})
	}
}

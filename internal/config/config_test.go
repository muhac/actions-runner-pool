package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

// withEnv runs fn with key=val temporarily set; cleared after.
func withEnv(t *testing.T, kv map[string]string, fn func()) {
	t.Helper()
	for k, v := range kv {
		t.Setenv(k, v)
	}
	fn()
}

func TestLoad_DefaultsApply(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL": "https://example.test",
	}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.Port != "8080" {
			t.Errorf("Port default = %q, want 8080", c.Port)
		}
		if c.RunnerImage != "myoung34/github-runner:latest" {
			t.Errorf("RunnerImage default = %q", c.RunnerImage)
		}
		if c.MaxConcurrentRunners != 4 {
			t.Errorf("MaxConcurrentRunners default = %d, want 4", c.MaxConcurrentRunners)
		}
		if c.LogLevel != slog.LevelInfo {
			t.Errorf("LogLevel default = %v, want info", c.LogLevel)
		}
		if len(c.RunnerCommand) == 0 {
			t.Errorf("RunnerCommand default empty")
		}
		if c.RunnerMaxLifetime != 2*time.Hour {
			t.Errorf("RunnerMaxLifetime default = %s, want 2h", c.RunnerMaxLifetime)
		}
		if c.AdminToken != "" {
			t.Errorf("AdminToken default = %q, want empty", c.AdminToken)
		}
		if c.RunnerWorkdirRoot != "" {
			t.Errorf("RunnerWorkdirRoot default = %q, want empty", c.RunnerWorkdirRoot)
		}
		if len(c.MaintenanceCommand) != 0 {
			t.Errorf("MaintenanceCommand default = %v, want nil", c.MaintenanceCommand)
		}
		if c.MaintenanceInterval != 0 {
			t.Errorf("MaintenanceInterval default = %v, want 0", c.MaintenanceInterval)
		}
	})
}

func TestLoad_RunnerWorkdirRoot_Trimmed(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL":            "https://example.test",
		"RUNNER_WORKDIR_ROOT": "  /tmp/runner  ",
	}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.RunnerWorkdirRoot != "/tmp/runner" {
			t.Fatalf("RunnerWorkdirRoot = %q, want /tmp/runner", c.RunnerWorkdirRoot)
		}
	})
}

func TestLoad_AdminTokenTrimmed(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL":    "https://example.test",
		"ADMIN_TOKEN": "  top-secret  ",
	}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.AdminToken != "top-secret" {
			t.Fatalf("AdminToken = %q, want %q", c.AdminToken, "top-secret")
		}
	})
}

func TestLoad_RunnerMaxLifetime_Custom(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL":            "https://example.test",
		"RUNNER_MAX_LIFETIME": "45m",
	}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.RunnerMaxLifetime != 45*time.Minute {
			t.Errorf("RunnerMaxLifetime = %s, want 45m", c.RunnerMaxLifetime)
		}
	})
}

func TestLoad_RunnerMaxLifetime_InvalidFallsBack(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL":            "https://example.test",
		"RUNNER_MAX_LIFETIME": "not-a-duration",
	}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.RunnerMaxLifetime != 2*time.Hour {
			t.Errorf("invalid duration should fall back to 2h, got %s", c.RunnerMaxLifetime)
		}
	})
}

// Negative or zero must fail at startup so an operator doesn't end up
// with the cap-deadlock failure mode they were trying to fix.
func TestLoad_RunnerMaxLifetime_NonPositiveRejected(t *testing.T) {
	for _, in := range []string{"0s", "-1m"} {
		t.Run(in, func(t *testing.T) {
			withEnv(t, map[string]string{
				"BASE_URL":            "https://example.test",
				"RUNNER_MAX_LIFETIME": in,
			}, func() {
				if _, err := Load(); err == nil {
					t.Fatalf("expected error for RUNNER_MAX_LIFETIME=%q", in)
				}
			})
		})
	}
}

func TestLoad_BaseURLRequired(t *testing.T) {
	// no BASE_URL
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when BASE_URL is unset")
	}
	if !strings.Contains(err.Error(), "BASE_URL") {
		t.Errorf("error should mention BASE_URL, got: %v", err)
	}
}

func TestLoad_InstanceID_Valid(t *testing.T) {
	for _, v := range []string{"prod", "ci-1", "abc.def", "x_y_z", "ABC123"} {
		withEnv(t, map[string]string{
			"BASE_URL":          "https://example.test",
			"GHARP_INSTANCE_ID": v,
		}, func() {
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load(%q): %v", v, err)
			}
			if cfg.InstanceID != v {
				t.Fatalf("InstanceID = %q, want %q", cfg.InstanceID, v)
			}
		})
	}
}

func TestLoad_InstanceID_Invalid(t *testing.T) {
	for _, v := range []string{"-bad", "with space", "slash/here", ".dot", "has*star"} {
		withEnv(t, map[string]string{
			"BASE_URL":          "https://example.test",
			"GHARP_INSTANCE_ID": v,
		}, func() {
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "GHARP_INSTANCE_ID") {
				t.Fatalf("want GHARP_INSTANCE_ID validation error for %q, got: %v", v, err)
			}
		})
	}
}

func TestLoad_SetupToken_UnsetLeavesItToMain(t *testing.T) {
	for _, v := range []string{"", "   "} {
		withEnv(t, map[string]string{
			"BASE_URL":    "https://example.test",
			"SETUP_TOKEN": v,
		}, func() {
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load(%q): %v", v, err)
			}
			if cfg.SetupToken != "" {
				t.Fatalf("SetupToken = %q, want empty", cfg.SetupToken)
			}
		})
	}
}

func TestLoad_SetupToken_Valid(t *testing.T) {
	const hex64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tests := []struct{ env, want string }{
		{hex64, hex64},
		{"  " + hex64 + "\n", hex64},
		{"AZaz09-._~AZaz09-._~AZaz09-._~xy", "AZaz09-._~AZaz09-._~AZaz09-._~xy"},
	}
	for _, tt := range tests {
		withEnv(t, map[string]string{
			"BASE_URL":    "https://example.test",
			"SETUP_TOKEN": tt.env,
		}, func() {
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load(%q): %v", tt.env, err)
			}
			if cfg.SetupToken != tt.want {
				t.Fatalf("SetupToken = %q, want %q", cfg.SetupToken, tt.want)
			}
		})
	}
}

func TestLoad_SetupToken_Invalid(t *testing.T) {
	tests := []struct{ name, env string }{
		{"too short", "0123456789abcdef0123456789abcde"},
		{"plus would decode as a space", "0123456789abcdef0123456789abcdef+"},
		{"slash", "0123456789abcdef0123456789abcdef/"},
		{"base64 padding", "0123456789abcdef0123456789abcdef="},
		{"ampersand", "0123456789abcdef&0123456789abcdef"},
		{"inner space", "0123456789abcdef 0123456789abcdef"},
		{"non-ascii", "0123456789abcdef0123456789abcdefé"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withEnv(t, map[string]string{
				"BASE_URL":    "https://example.test",
				"SETUP_TOKEN": tt.env,
			}, func() {
				_, err := Load()
				if err == nil || !strings.Contains(err.Error(), "SETUP_TOKEN") {
					t.Fatalf("want SETUP_TOKEN validation error, got: %v", err)
				}
				if strings.Contains(err.Error(), tt.env) {
					t.Fatalf("error echoes the secret: %v", err)
				}
			})
		})
	}
}

func TestLoad_RunnerCommandInvalidJSON(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL":       "https://example.test",
		"RUNNER_COMMAND": "not-json",
	}, func() {
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "RUNNER_COMMAND") {
			t.Fatalf("want RUNNER_COMMAND parse error, got: %v", err)
		}
	})
}

func TestLoad_RunnerCommandWrongType(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL":       "https://example.test",
		"RUNNER_COMMAND": `{"foo":"bar"}`,
	}, func() {
		_, err := Load()
		if err == nil {
			t.Fatal("want error for non-array JSON")
		}
	})
}

func TestLoad_RunnerCommandEmptyArray(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL":       "https://example.test",
		"RUNNER_COMMAND": `[]`,
	}, func() {
		_, err := Load()
		if err == nil {
			t.Fatal("want error for empty array")
		}
	})
}

func TestLoad_RunnerCommandMissingPlaceholder(t *testing.T) {
	for _, p := range requiredPlaceholders {
		t.Run(p, func(t *testing.T) {
			// Build a minimal command containing every placeholder EXCEPT p.
			parts := []string{"docker", "run"}
			for _, q := range requiredPlaceholders {
				if q == p {
					continue
				}
				parts = append(parts, q)
			}
			parts = append(parts, "{{.Image}}")
			cmd := jsonStringArray(t, parts)

			withEnv(t, map[string]string{
				"BASE_URL":       "https://example.test",
				"RUNNER_COMMAND": cmd,
			}, func() {
				_, err := Load()
				if err == nil {
					t.Fatalf("expected error when %s missing", p)
				}
				if !strings.Contains(err.Error(), p) {
					t.Errorf("error should name missing placeholder %s, got: %v", p, err)
				}
			})
		})
	}
}

func TestLoad_RunnerCommandValidArray(t *testing.T) {
	cmd := jsonStringArray(t, []string{
		"docker", "run", "--rm",
		"--name", "{{.ContainerName}}",
		"-e", "REPO_URL={{.RepoURL}}",
		"-e", "RUNNER_TOKEN={{.RegistrationToken}}",
		"-e", "RUNNER_NAME={{.RunnerName}}",
		"-e", "LABELS={{.Labels}}",
		"{{.Image}}",
	})
	withEnv(t, map[string]string{
		"BASE_URL":       "https://example.test",
		"RUNNER_COMMAND": cmd,
	}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if got, want := len(c.RunnerCommand), 14; got != want {
			t.Errorf("RunnerCommand len = %d, want %d", got, want)
		}
	})
}

func TestLoad_LogLevelMapping(t *testing.T) {
	cases := map[string]slog.Level{
		"debug":   slog.LevelDebug,
		"info":    slog.LevelInfo,
		"warn":    slog.LevelWarn,
		"warning": slog.LevelWarn,
		"error":   slog.LevelError,
		"weird":   slog.LevelInfo, // unknown -> info
		"":        slog.LevelInfo,
	}
	for in, want := range cases {
		t.Run(in, func(t *testing.T) {
			env := map[string]string{"BASE_URL": "https://example.test"}
			if in != "" {
				env["LOG_LEVEL"] = in
			}
			withEnv(t, env, func() {
				c, err := Load()
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if c.LogLevel != want {
					t.Errorf("LogLevel(%q) = %v, want %v", in, c.LogLevel, want)
				}
			})
		})
	}
}

func TestLoad_MaxConcurrentRunnersInvalid(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL":               "https://example.test",
		"MAX_CONCURRENT_RUNNERS": "not-a-number",
	}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.MaxConcurrentRunners != 4 {
			t.Errorf("invalid int should fall back to default 4, got %d", c.MaxConcurrentRunners)
		}
	})
}

func TestLoad_MaxConcurrentRunnersBelowOne(t *testing.T) {
	for _, in := range []string{"0", "-1", "-100"} {
		t.Run(in, func(t *testing.T) {
			withEnv(t, map[string]string{
				"BASE_URL":               "https://example.test",
				"MAX_CONCURRENT_RUNNERS": in,
			}, func() {
				_, err := Load()
				if err == nil {
					t.Fatalf("expected error for MAX_CONCURRENT_RUNNERS=%s", in)
				}
				if !strings.Contains(err.Error(), "MAX_CONCURRENT_RUNNERS") {
					t.Errorf("error should mention MAX_CONCURRENT_RUNNERS, got: %v", err)
				}
			})
		})
	}
}

func TestLoad_GitHubAPIBase(t *testing.T) {
	cases := []struct {
		name string
		set  string
		want string
	}{
		{"default", "", "https://api.github.com"},
		{"override", "https://gh.example.com/api/v3", "https://gh.example.com/api/v3"},
		{"trailing-slash-stripped", "https://gh.example.com/api/v3/", "https://gh.example.com/api/v3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"BASE_URL": "https://example.test"}
			if tc.set != "" {
				env["GITHUB_API_BASE"] = tc.set
			}
			withEnv(t, env, func() {
				c, err := Load()
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if c.GitHubAPIBase != tc.want {
					t.Errorf("GitHubAPIBase = %q, want %q", c.GitHubAPIBase, tc.want)
				}
			})
		})
	}
}

func TestLoad_GitHubAPIBaseInvalid(t *testing.T) {
	for _, in := range []string{"/", "not a url", "no-scheme.example.com"} {
		t.Run(in, func(t *testing.T) {
			withEnv(t, map[string]string{
				"BASE_URL":        "https://example.test",
				"GITHUB_API_BASE": in,
			}, func() {
				_, err := Load()
				if err == nil {
					t.Fatalf("expected error for %q", in)
				}
				if !strings.Contains(err.Error(), "GITHUB_API_BASE") {
					t.Errorf("error should mention GITHUB_API_BASE, got: %v", err)
				}
			})
		})
	}
}

func TestLoad_BaseURLTrailingSlashStripped(t *testing.T) {
	withEnv(t, map[string]string{"BASE_URL": "https://example.test/"}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if c.BaseURL != "https://example.test" {
			t.Errorf("BaseURL = %q, want trailing slash stripped", c.BaseURL)
		}
	})
}

func TestLoad_RunnerLabels(t *testing.T) {
	cases := []struct {
		name string
		set  string
		want []string
	}{
		{"unset-defaults-self-hosted", "", []string{"self-hosted"}},
		{"single", "self-hosted", []string{"self-hosted"}},
		{"multi-with-spaces", "self-hosted, gpu , linux", []string{"self-hosted", "gpu", "linux"}},
		{"empty-segments-skipped", ",,foo,,bar,", []string{"foo", "bar"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"BASE_URL": "https://example.test"}
			if tc.set != "" {
				env["RUNNER_LABELS"] = tc.set
			}
			withEnv(t, env, func() {
				c, err := Load()
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if !equalStrings(c.RunnerLabels, tc.want) {
					t.Errorf("RunnerLabels = %v, want %v", c.RunnerLabels, tc.want)
				}
			})
		})
	}
}

func TestLoad_RunnerDynamicLabelPrefixes(t *testing.T) {
	cases := []struct {
		name string
		set  string
		want []string
	}{
		{"unset-defaults-gharp", "", []string{"gharp-"}},
		{"single", "team-", []string{"team-"}},
		{"multi-with-spaces-and-case", " Gharp-, Team- ", []string{"gharp-", "team-"}},
		{"empty-segments-skipped", ",,foo-,,bar-,", []string{"foo-", "bar-"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"BASE_URL": "https://example.test"}
			if tc.set != "" {
				env["RUNNER_DYNAMIC_LABEL_PREFIXES"] = tc.set
			}
			withEnv(t, env, func() {
				c, err := Load()
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if !equalStrings(c.RunnerDynamicLabelPrefixes, tc.want) {
					t.Errorf("RunnerDynamicLabelPrefixes = %v, want %v", c.RunnerDynamicLabelPrefixes, tc.want)
				}
			})
		})
	}
}

func TestLoad_AllowPublicRepos(t *testing.T) {
	cases := []struct {
		name string
		set  string
		want bool
	}{
		{"unset-defaults-false", "", false},
		{"true", "true", true},
		{"true-case-insensitive", "TRUE", true},
		{"false", "false", false},
		{"anything-else-false", "yes", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"BASE_URL": "https://example.test"}
			if tc.set != "" {
				env["ALLOW_PUBLIC_REPOS"] = tc.set
			}
			withEnv(t, env, func() {
				c, err := Load()
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if c.AllowPublicRepos != tc.want {
					t.Errorf("AllowPublicRepos = %v, want %v", c.AllowPublicRepos, tc.want)
				}
			})
		})
	}
}

func TestAdminWrites_NeedFlagAndToken(t *testing.T) {
	cases := []struct {
		name       string
		cfg        *Config
		enabled    bool
		needsToken bool
	}{
		{"nil", nil, false, false},
		{"neither", &Config{}, false, false},
		{"token only", &Config{AdminToken: "t"}, false, false},
		{"flag only", &Config{AllowAdminEdit: true}, false, true},
		{"both", &Config{AllowAdminEdit: true, AdminToken: "t"}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.AdminWritesEnabled(); got != tc.enabled {
				t.Errorf("AdminWritesEnabled = %v, want %v", got, tc.enabled)
			}
			if got := tc.cfg.AdminEditNeedsToken(); got != tc.needsToken {
				t.Errorf("AdminEditNeedsToken = %v, want %v", got, tc.needsToken)
			}
		})
	}
}

func TestLoad_AllowAdminEdit(t *testing.T) {
	cases := []struct {
		name string
		set  string
		want bool
	}{
		{"unset-defaults-false", "", false},
		{"true", "true", true},
		{"true-case-insensitive", "TRUE", true},
		{"false", "false", false},
		{"anything-else-false", "yes", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"BASE_URL": "https://example.test"}
			if tc.set != "" {
				env["ALLOW_ADMIN_EDIT"] = tc.set
			}
			withEnv(t, env, func() {
				c, err := Load()
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if c.AllowAdminEdit != tc.want {
					t.Errorf("AllowAdminEdit = %v, want %v", c.AllowAdminEdit, tc.want)
				}
			})
		})
	}
}

func TestLoad_RepoAllowlist(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL":       "https://example.test",
		"REPO_ALLOWLIST": " Alice/Public, ,bob/api,",
	}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if !equalStrings(c.RepoAllowlist, []string{"Alice/Public", "bob/api"}) {
			t.Errorf("RepoAllowlist = %v", c.RepoAllowlist)
		}
		if _, ok := c.RepoAllowlistSet["alice/public"]; !ok {
			t.Errorf("RepoAllowlistSet missing alice/public: %+v", c.RepoAllowlistSet)
		}
		if _, ok := c.RepoAllowlistSet["bob/api"]; !ok {
			t.Errorf("RepoAllowlistSet missing bob/api: %+v", c.RepoAllowlistSet)
		}
	})
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// helper: serialize a []string as JSON without bringing in a dep.
func jsonStringArray(t *testing.T, parts []string) string {
	t.Helper()
	var b strings.Builder
	b.WriteByte('[')
	for i, s := range parts {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		for _, r := range s {
			switch r {
			case '"':
				b.WriteString(`\"`)
			case '\\':
				b.WriteString(`\\`)
			default:
				b.WriteRune(r)
			}
		}
		b.WriteByte('"')
	}
	b.WriteByte(']')
	return b.String()
}

func TestLoad_MaintenanceCommand_ValidBothSet(t *testing.T) {
	cmd := jsonStringArray(t, []string{"docker", "system", "prune", "-f"})
	withEnv(t, map[string]string{
		"BASE_URL":             "https://example.test",
		"MAINTENANCE_COMMAND":  cmd,
		"MAINTENANCE_INTERVAL": "6h",
	}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if !equalStrings(c.MaintenanceCommand, []string{"docker", "system", "prune", "-f"}) {
			t.Errorf("MaintenanceCommand = %v", c.MaintenanceCommand)
		}
		if c.MaintenanceInterval != 6*time.Hour {
			t.Errorf("MaintenanceInterval = %v, want 6h", c.MaintenanceInterval)
		}
	})
}

func TestLoad_MaintenanceCommand_InvalidJSON(t *testing.T) {
	withEnv(t, map[string]string{
		"BASE_URL":            "https://example.test",
		"MAINTENANCE_COMMAND": "not-json",
	}, func() {
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "MAINTENANCE_COMMAND") {
			t.Fatalf("want MAINTENANCE_COMMAND parse error, got: %v", err)
		}
	})
}

func TestLoad_MaintenanceCommand_OnlyCommandNoInterval(t *testing.T) {
	cmd := jsonStringArray(t, []string{"echo", "clean"})
	withEnv(t, map[string]string{
		"BASE_URL":            "https://example.test",
		"MAINTENANCE_COMMAND": cmd,
		// MAINTENANCE_INTERVAL intentionally absent
	}, func() {
		c, err := Load()
		if err != nil {
			t.Fatalf("Load should succeed even with partial config: %v", err)
		}
		// command stored but interval zero — both must be set to enable
		if len(c.MaintenanceCommand) == 0 {
			t.Errorf("MaintenanceCommand should be stored even when interval missing")
		}
		if c.MaintenanceInterval != 0 {
			t.Errorf("MaintenanceInterval should default to 0, got %v", c.MaintenanceInterval)
		}
	})
}

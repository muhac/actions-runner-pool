// Package config provides environment-based configuration for the autoscaler.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The instance ID becomes part of the Docker container name.
var instanceIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// Restrict setup tokens to URL-unreserved characters. A literal + in the
// query would decode as a space.
var setupTokenPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{32,}$`)

// Config combines environment settings with values resolved at startup.
type Config struct {
	Port             string
	BaseURL          string
	StoreDSN         string
	AdminToken       string
	RunnerImage      string
	RunnerNamePrefix string
	// main fills in the stored ID unless GHARP_INSTANCE_ID overrides it.
	InstanceID string
	// main loads the signing key from SQLite so callbacks survive restarts.
	SetupStateKey []byte
	// main generates a fresh setup token when SETUP_TOKEN is unset.
	SetupToken string
	// Scheduler and reconciler share RunnerNamePrefix + InstanceID + "-".
	ContainerNamePrefix string
	RunnerCommand       []string
	RunnerLabels        []string
	// Normalized once for webhook admission.
	RunnerLabelSet             map[string]struct{}
	RunnerDynamicLabelPrefixes []string
	AllowPublicRepos           bool
	// Handlers must use AdminWritesEnabled because the flag alone cannot authenticate callers.
	AllowAdminEdit bool
	RepoAllowlist  []string
	// Public repository exceptions, normalized for case-insensitive lookup.
	RepoAllowlistSet     map[string]struct{}
	MaxConcurrentRunners int
	// Lifetime includes startup and time spent running a job.
	RunnerMaxLifetime    time.Duration
	ShutdownDrainTimeout time.Duration
	DockerHost           string
	RunnerWorkdirRoot    string
	RunnerGroupID        int64
	RunnerUsesJITConfig  bool
	// Maintenance runs argv directly, without template expansion.
	MaintenanceCommand  []string
	MaintenanceInterval time.Duration
	GitHubAPIBase       string
	GitHubWebBase       string
	LogLevel            slog.Level
}

var defaultRunnerCommand = []string{
	"docker", "run", "--rm",
	"--name", "{{.ContainerName}}",
	"-e", "REPO_URL={{.RepoURL}}",
	"-e", "RUNNER_TOKEN={{.RegistrationToken}}",
	"-e", "RUNNER_NAME={{.RunnerName}}",
	"-e", "LABELS={{.Labels}}",
	"-e", "EPHEMERAL=1",
	"{{.Image}}",
}

var requiredPlaceholders = []string{
	"{{.ContainerName}}",
	"{{.RunnerName}}",
	"{{.RepoURL}}",
	"{{.Labels}}",
}

// Load reads environment variables and returns a validated Config.
func Load() (*Config, error) {
	c := &Config{
		Port:                 envOr("PORT", "8080"),
		BaseURL:              strings.TrimRight(os.Getenv("BASE_URL"), "/"),
		StoreDSN:             envOr("STORE_DSN", "file:gharp.db?_pragma=journal_mode(WAL)"),
		AdminToken:           strings.TrimSpace(os.Getenv("ADMIN_TOKEN")),
		SetupToken:           strings.TrimSpace(os.Getenv("SETUP_TOKEN")),
		RunnerImage:          envOr("RUNNER_IMAGE", "myoung34/github-runner:latest"),
		RunnerNamePrefix:     envOr("RUNNER_NAME_PREFIX", "gharp-"),
		InstanceID:           strings.TrimSpace(os.Getenv("GHARP_INSTANCE_ID")),
		MaxConcurrentRunners: envInt("MAX_CONCURRENT_RUNNERS", 4),
		RunnerMaxLifetime:    envDuration("RUNNER_MAX_LIFETIME", 2*time.Hour),
		ShutdownDrainTimeout: envDuration("SHUTDOWN_DRAIN_TIMEOUT", 30*time.Second),
		DockerHost:           os.Getenv("DOCKER_HOST"),
		RunnerWorkdirRoot:    strings.TrimSpace(os.Getenv("RUNNER_WORKDIR_ROOT")),
		MaintenanceInterval:  envDuration("MAINTENANCE_INTERVAL", 0),
		GitHubAPIBase:        strings.TrimRight(envOr("GITHUB_API_BASE", "https://api.github.com"), "/"),
		GitHubWebBase:        strings.TrimRight(envOr("GITHUB_WEB_BASE", "https://github.com"), "/"),
		RunnerLabels:         parseLabels(os.Getenv("RUNNER_LABELS")),
		RunnerDynamicLabelPrefixes: parseDynamicLabelPrefixes(
			os.Getenv("RUNNER_DYNAMIC_LABEL_PREFIXES"),
		),
		AllowPublicRepos: envBool("ALLOW_PUBLIC_REPOS"),
		AllowAdminEdit:   envBool("ALLOW_ADMIN_EDIT"),
		RepoAllowlist:    parseList(os.Getenv("REPO_ALLOWLIST")),
		LogLevel:         parseLogLevel(envOr("LOG_LEVEL", "info")),
	}

	if c.BaseURL == "" {
		return nil, errors.New("BASE_URL is required (must be reachable from GitHub)")
	}

	if c.MaxConcurrentRunners < 1 {
		return nil, fmt.Errorf("MAX_CONCURRENT_RUNNERS must be >= 1, got %d", c.MaxConcurrentRunners)
	}

	if c.RunnerMaxLifetime <= 0 {
		return nil, fmt.Errorf("RUNNER_MAX_LIFETIME must be a positive duration, got %s", c.RunnerMaxLifetime)
	}

	if c.ShutdownDrainTimeout <= 0 {
		return nil, fmt.Errorf("SHUTDOWN_DRAIN_TIMEOUT must be a positive duration, got %s", c.ShutdownDrainTimeout)
	}

	if c.RunnerNamePrefix == "" {
		return nil, errors.New("RUNNER_NAME_PREFIX must be non-empty")
	}

	if c.InstanceID != "" && !instanceIDPattern.MatchString(c.InstanceID) {
		return nil, fmt.Errorf("GHARP_INSTANCE_ID %q must match %s (docker container-name charset)", c.InstanceID, instanceIDPattern)
	}

	if c.SetupToken != "" && !setupTokenPattern.MatchString(c.SetupToken) {
		// Keep the secret out of startup errors.
		return nil, errors.New("SETUP_TOKEN must be at least 32 characters from A-Z a-z 0-9 - . _ ~ (try `openssl rand -hex 32`), or unset to have gharp generate one on every start")
	}

	if u, err := url.Parse(c.GitHubAPIBase); err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("GITHUB_API_BASE must be an absolute URL with scheme and host, got %q", c.GitHubAPIBase)
	}
	if u, err := url.Parse(c.GitHubWebBase); err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("GITHUB_WEB_BASE must be an absolute URL with scheme and host, got %q", c.GitHubWebBase)
	}

	cmd, err := loadRunnerCommand()
	if err != nil {
		return nil, fmt.Errorf("RUNNER_COMMAND: %w", err)
	}
	c.RunnerCommand = cmd

	c.RunnerLabelSet = make(map[string]struct{}, len(c.RunnerLabels))
	for _, l := range c.RunnerLabels {
		c.RunnerLabelSet[strings.ToLower(strings.TrimSpace(l))] = struct{}{}
	}
	for i, prefix := range c.RunnerDynamicLabelPrefixes {
		c.RunnerDynamicLabelPrefixes[i] = strings.ToLower(strings.TrimSpace(prefix))
	}
	c.RepoAllowlistSet = make(map[string]struct{}, len(c.RepoAllowlist))
	for _, repo := range c.RepoAllowlist {
		c.RepoAllowlistSet[strings.ToLower(strings.TrimSpace(repo))] = struct{}{}
	}

	joined := strings.Join(c.RunnerCommand, " ")
	for _, p := range requiredPlaceholders {
		if !strings.Contains(joined, p) {
			return nil, fmt.Errorf("RUNNER_COMMAND missing required placeholder %s", p)
		}
	}

	register, jit, err := runnerCredentialPlaceholders(c.RunnerCommand)
	if err != nil {
		return nil, err
	}
	if register == jit {
		return nil, errors.New("RUNNER_COMMAND must use exactly one of {{.RegistrationToken}} and {{.JITConfig}}")
	}
	c.RunnerUsesJITConfig = jit
	c.RunnerGroupID = 1
	if jit {
		group, err := strconv.ParseInt(envOr("RUNNER_GROUP_ID", "1"), 10, 64)
		if err != nil || group < 1 {
			return nil, errors.New("RUNNER_GROUP_ID must be a positive integer")
		}
		c.RunnerGroupID = group
	}

	maintCmd, err := loadMaintenanceCommand()
	if err != nil {
		return nil, fmt.Errorf("MAINTENANCE_COMMAND: %w", err)
	}
	c.MaintenanceCommand = maintCmd

	hasCmd := len(c.MaintenanceCommand) > 0
	hasInterval := c.MaintenanceInterval > 0
	if hasCmd && !hasInterval {
		slog.Default().Warn("MAINTENANCE_COMMAND is set but MAINTENANCE_INTERVAL is missing or zero — periodic maintenance disabled")
	}
	if hasInterval && !hasCmd {
		slog.Default().Warn("MAINTENANCE_INTERVAL is set but MAINTENANCE_COMMAND is empty — periodic maintenance disabled")
	}

	if c.RunnerWorkdirRoot != "" {
		if err := os.MkdirAll(c.RunnerWorkdirRoot, 0o700); err != nil {
			return nil, fmt.Errorf("RUNNER_WORKDIR_ROOT %q is not accessible: %w", c.RunnerWorkdirRoot, err)
		}
	}

	return c, nil
}

// AdminWritesEnabled requires both opt-in and a token to authenticate callers.
func (c *Config) AdminWritesEnabled() bool {
	return c != nil && c.AllowAdminEdit && c.AdminToken != ""
}

// AdminEditNeedsToken reports a request for writes without authentication.
func (c *Config) AdminEditNeedsToken() bool {
	return c != nil && c.AllowAdminEdit && c.AdminToken == ""
}

func loadRunnerCommand() ([]string, error) {
	raw := os.Getenv("RUNNER_COMMAND")
	if raw == "" {
		return append([]string(nil), defaultRunnerCommand...), nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("must be a JSON array of strings: %w", err)
	}
	if len(out) == 0 {
		return nil, errors.New("must be a non-empty JSON array")
	}
	return out, nil
}

func loadMaintenanceCommand() ([]string, error) {
	raw := strings.TrimSpace(os.Getenv("MAINTENANCE_COMMAND"))
	if raw == "" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("must be a JSON array of strings: %w", err)
	}
	if len(out) == 0 {
		return nil, errors.New("must be a non-empty JSON array")
	}
	return out, nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envBool(key string) bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(key)), "true")
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// Only the empty string selects the default. A nonempty list with no
// usable labels yields an empty set, which disables label filtering.
func parseLabels(s string) []string {
	if s == "" {
		return []string{"self-hosted"}
	}
	return parseList(s)
}

func parseDynamicLabelPrefixes(s string) []string {
	if s == "" {
		return []string{"gharp-"}
	}
	return parseList(s)
}

func parseList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		p := strings.TrimSpace(part)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

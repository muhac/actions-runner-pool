package store

import "time"

// AppConfig holds GitHub App credentials and configuration.
type AppConfig struct {
	AppID         int64
	Slug          string
	WebhookSecret string
	PEM           []byte
	ClientID      string
	ClientSecret  string
	BaseURL       string
	CreatedAt     time.Time
}

// Installation represents a GitHub App installation.
type Installation struct {
	ID           int64
	AccountID    int64
	AccountLogin string
	AccountType  string
	CreatedAt    time.Time
}

// RepoInstallation maps a repository to an installation.
type RepoInstallation struct {
	Repo           string
	InstallationID int64
}

// Job records a workflow job and its local scheduling state.
type Job struct {
	ID           int64
	Repo         string
	JobName      string
	RunID        int64
	RunAttempt   int64
	WorkflowName string
	Action       string
	Labels       string
	DedupeKey    string
	PayloadJSON  string
	Status       string
	Conclusion   string
	RunnerID     int64
	RunnerName   string
	ReceivedAt   time.Time
	UpdatedAt    time.Time
}

// JobStatuses and RunnerStatuses keep zero-count series visible in metrics.
var JobStatuses = []string{"pending", "dispatched", "in_progress", "completed"}
var RunnerStatuses = []string{"starting", "idle", "busy", "finished"}

type JobListFilter struct {
	Statuses []string
	Repo     string
	Limit    int
}

type Summary struct {
	JobsByStatus    map[string]int64
	RunnersByStatus map[string]int64
}

// Runner represents a GitHub Actions runner managed by the autoscaler.
type Runner struct {
	ContainerName string
	Repo          string
	RunnerName    string
	Labels        string
	Status        string
	StartedAt     time.Time
	FinishedAt    *time.Time
}

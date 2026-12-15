package store

import "context"

// Store defines the interface for persisting job, runner, and app configuration.
type Store interface {
	// SaveAppConfig returns ErrAppConfigExists for the same base URL.
	SaveAppConfig(ctx context.Context, cfg *AppConfig) error
	GetAppConfig(ctx context.Context) (*AppConfig, error)
	// Each setter changes one credential and returns ErrNoAppConfig if setup is missing.
	UpdateAppConfigWebhookSecret(ctx context.Context, secret string) error
	UpdateAppConfigPEM(ctx context.Context, pem []byte) error
	UpdateAppConfigClientSecret(ctx context.Context, secret string) error

	UpsertInstallation(ctx context.Context, inst *Installation) error
	ListInstallations(ctx context.Context) ([]*Installation, error)

	UpsertRepoInstallation(ctx context.Context, repoFullName string, installationID int64) error
	RemoveRepoInstallation(ctx context.Context, repoFullName string) error
	InstallationForRepo(ctx context.Context, repoFullName string) (*Installation, error)
	// ListAllInstallationRepos includes repositories without active runners.
	ListAllInstallationRepos(ctx context.Context) ([]RepoInstallation, error)

	InsertJobIfNew(ctx context.Context, j *Job) (inserted bool, err error)
	GetJob(ctx context.Context, jobID int64) (*Job, error)
	// MarkJobDispatched starts or refreshes the replay window without
	// overwriting a runner binding or a terminal result.
	MarkJobDispatched(ctx context.Context, jobID int64) error
	// MarkJobInProgress binds a runner only to a pending or dispatched job.
	// Update the runner only if the job advanced.
	MarkJobInProgress(ctx context.Context, jobID int64, runnerID int64, runnerName string) (advanced bool, err error)
	// MarkJobCompleted preserves the first terminal result. Missing or
	// already completed jobs return false to suppress runner updates.
	MarkJobCompleted(ctx context.Context, jobID int64, conclusion string) (completed bool, err error)
	// CancelJobIfPending cancels only pending or dispatched jobs.
	CancelJobIfPending(ctx context.Context, jobID int64) (cancelled bool, err error)
	// CancelPendingJobsForRepo returns the number of pending or dispatched
	// jobs cancelled after repository access was removed.
	CancelPendingJobsForRepo(ctx context.Context, repoFullName string) (int64, error)
	// RetryJobIfCompleted clears the result and binding and returns the job to pending.
	RetryJobIfCompleted(ctx context.Context, jobID int64) (retried bool, err error)
	ListJobs(ctx context.Context, f JobListFilter) ([]*Job, error)
	Summary(ctx context.Context) (*Summary, error)
	// PendingJobs includes pending jobs and dispatched jobs whose last
	// update is older than DispatchedReplayAge. Dispatch checks the same
	// threshold to suppress duplicate launches.
	PendingJobs(ctx context.Context) ([]*Job, error)

	InsertRunner(ctx context.Context, r *Runner) error
	UpdateRunnerStatus(ctx context.Context, containerName, status string) error
	UpdateRunnerStatusByName(ctx context.Context, runnerName, status string) error
	ActiveRunnerCount(ctx context.Context) (int, error)
	ListActiveRunners(ctx context.Context) ([]*Runner, error)

	Close() error
}

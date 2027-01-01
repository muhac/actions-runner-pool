// Package scheduler dispatches stored workflow jobs and replays unclaimed work.
package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/muhac/actions-runner-pool/internal/config"
	"github.com/muhac/actions-runner-pool/internal/github"
	"github.com/muhac/actions-runner-pool/internal/runner"
	"github.com/muhac/actions-runner-pool/internal/store"
)

type Launcher interface {
	Launch(ctx context.Context, spec runner.Spec) error
}

type GitHubClient interface {
	AppJWT(pem []byte, appID int64) (string, error)
	InstallationToken(ctx context.Context, jwt string, installationID int64) (string, error)
	RegistrationToken(ctx context.Context, installationToken, repoFullName string) (string, error)
	GenerateJITConfig(ctx context.Context, installationToken, owner, repo, name string, runnerGroupID int64, labels []string, workFolder string) (string, error)
	WorkflowJob(ctx context.Context, installationToken, repoFullName string, jobID int64) (*github.WorkflowJobStatus, error)
}

// Scheduler manages the dispatch of GitHub workflow jobs to runners.
type Scheduler struct {
	cfg    *config.Config
	store  store.Store
	gh     GitHubClient
	runner Launcher
	jobCh  chan int64
	log    *slog.Logger

	capBackoff              time.Duration
	launchRetryMax          int
	launchRetryBackoff      time.Duration
	replayPeriod            time.Duration
	notFoundConfirmDelay    time.Duration
	noInstallationCancelAge time.Duration
	nameFn                  func(jobID int64) (string, string)
	nowFn                   func() time.Time

	// Track delayed retries so shutdown can stop them before the queue loses its reader.
	timersMu      sync.Mutex
	pendingTimers map[*time.Timer]struct{}
}

func New(cfg *config.Config, st store.Store, gh GitHubClient, rn Launcher, log *slog.Logger) *Scheduler {
	return &Scheduler{
		cfg:                  cfg,
		store:                st,
		gh:                   gh,
		runner:               rn,
		jobCh:                make(chan int64, 256),
		log:                  log,
		capBackoff:           2 * time.Second,
		launchRetryMax:       3,
		launchRetryBackoff:   1 * time.Second,
		replayPeriod:         1 * time.Minute,
		notFoundConfirmDelay: 2 * time.Second,
		// Allow time for an out-of-order installation webhook.
		noInstallationCancelAge: 1 * time.Minute,
		nameFn:                  newNameFn(effectiveContainerPrefix(cfg)),
		nowFn:                   time.Now,
		pendingTimers:           map[*time.Timer]struct{}{},
	}
}

// Enqueue never blocks the webhook handler. Replay covers a full channel.
func (s *Scheduler) Enqueue(jobID int64) {
	select {
	case s.jobCh <- jobID:
	default:
		s.log.Warn("scheduler queue full, job remains pending in store", "job_id", jobID)
	}
}

// Run starts the scheduler loop; blocks until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) error {
	return s.RunWithDrain(ctx, ctx)
}

// RunWithDrain stops the loop on runCtx cancellation. The current dispatch
// uses drainCtx so shutdown can give it time to finish.
func (s *Scheduler) RunWithDrain(runCtx, drainCtx context.Context) error {
	defer s.stopPendingTimers()
	s.replay(runCtx)
	ticker := time.NewTicker(s.replayPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-runCtx.Done():
			return runCtx.Err()
		case jobID := <-s.jobCh:
			s.dispatchWithContext(runCtx, drainCtx, jobID)
			if runCtx.Err() != nil {
				return runCtx.Err()
			}
		case <-ticker.C:
			s.replay(runCtx)
		}
	}
}

func (s *Scheduler) scheduleReEnqueue(runCtx context.Context, jobID int64) {
	var t *time.Timer
	t = time.AfterFunc(s.capBackoff, func() {
		s.timersMu.Lock()
		delete(s.pendingTimers, t)
		s.timersMu.Unlock()
		if runCtx.Err() != nil {
			return
		}
		s.Enqueue(jobID)
	})
	s.timersMu.Lock()
	s.pendingTimers[t] = struct{}{}
	s.timersMu.Unlock()
}

func (s *Scheduler) stopPendingTimers() {
	s.timersMu.Lock()
	timers := s.pendingTimers
	s.pendingTimers = map[*time.Timer]struct{}{}
	s.timersMu.Unlock()
	for t := range timers {
		t.Stop()
	}
}

func (s *Scheduler) replay(ctx context.Context) {
	jobs, err := s.store.PendingJobs(ctx)
	if err != nil {
		s.log.Error("scheduler replay: PendingJobs failed", "err", err)
		return
	}
	if len(jobs) == 0 {
		return
	}
	s.log.Info("scheduler replay", "pending", len(jobs))
	for _, j := range jobs {
		s.Enqueue(j.ID)
	}
}

func (s *Scheduler) dispatch(ctx context.Context, jobID int64) {
	s.dispatchWithContext(ctx, ctx, jobID)
}

func (s *Scheduler) dispatchWithContext(runCtx, drainCtx context.Context, jobID int64) {
	// Discard obsolete queue entries before the capacity check to avoid
	// repeatedly scheduling them while the pool is full.
	job, err := s.store.GetJob(drainCtx, jobID)
	if err != nil {
		s.log.Error("dispatch: GetJob failed; leaving pending", "job_id", jobID, "err", err)
		return
	}
	if job == nil {
		s.log.Warn("dispatch: job not found", "job_id", jobID)
		return
	}
	if job.Status != "pending" && job.Status != "dispatched" {
		s.log.Debug("dispatch: job no longer rescuable, skipping", "job_id", jobID, "status", job.Status)
		return
	}
	// Backoff and replay can enqueue the same ID. GitHub may still report
	// queued while a runner starts, so enforce the replay window here too.
	if job.Status == "dispatched" {
		if age := s.nowFn().Sub(job.UpdatedAt); age < store.DispatchedReplayAge {
			s.log.Debug("dispatch: dispatched recently, skipping duplicate copy", "job_id", jobID, "age", age)
			return
		}
	}

	// Check capacity before spending GitHub API quota.
	n, err := s.store.ActiveRunnerCount(drainCtx)
	if err != nil {
		s.log.Error("dispatch: ActiveRunnerCount failed; leaving pending", "job_id", jobID, "err", err)
		return
	}
	if n >= s.cfg.MaxConcurrentRunners {
		s.log.Debug("dispatch: at concurrency cap, scheduling re-enqueue", "job_id", jobID, "active", n, "cap", s.cfg.MaxConcurrentRunners, "backoff", s.capBackoff)
		// Delay this job without blocking the dispatch loop.
		s.scheduleReEnqueue(runCtx, jobID)
		return
	}

	inst, err := s.store.InstallationForRepo(drainCtx, job.Repo)
	if err != nil {
		s.log.Error("dispatch: InstallationForRepo failed", "job_id", jobID, "repo", job.Repo, "err", err)
		return
	}
	if inst == nil {
		// A missing mapping can mean a delayed installation event or removal.
		// Give new jobs a grace period, then cancel to stop indefinite replay.
		age := s.nowFn().Sub(job.ReceivedAt)
		if age < s.noInstallationCancelAge {
			s.log.Warn("dispatch: no installation for repo; leaving young pending row for next replay", "job_id", jobID, "repo", job.Repo, "age", age)
			return
		}
		s.log.Info("dispatch: no installation for repo; cancelling stale job", "job_id", jobID, "repo", job.Repo, "age", age)
		if cancelled, err := s.store.CancelJobIfPending(drainCtx, jobID); err != nil {
			s.log.Error("dispatch: CancelJobIfPending after missing installation failed", "job_id", jobID, "err", err)
		} else if !cancelled {
			s.log.Info("dispatch: cancel was a no-op (job already terminal)", "job_id", jobID)
		}
		return
	}

	appCfg, err := s.store.GetAppConfig(drainCtx)
	if err != nil || appCfg == nil {
		s.log.Error("dispatch: GetAppConfig failed; leaving pending", "job_id", jobID, "err", err)
		return
	}

	jwtStr, err := s.gh.AppJWT(appCfg.PEM, appCfg.AppID)
	if err != nil {
		s.log.Error("dispatch: AppJWT failed", "job_id", jobID, "err", err)
		return
	}
	instTok, err := s.gh.InstallationToken(drainCtx, jwtStr, inst.ID)
	if err != nil {
		s.log.Error("dispatch: InstallationToken failed", "job_id", jobID, "err", err)
		return
	}
	var regTok string
	if !s.cfg.RunnerUsesJITConfig {
		regTok, err = s.gh.RegistrationToken(drainCtx, instTok, job.Repo)
		if err != nil {
			s.log.Error("dispatch: RegistrationToken failed", "job_id", jobID, "repo", job.Repo, "err", err)
			return
		}
	}

	// Register the job's full label set, including dynamic labels. The pool's
	// configured labels only control admission.
	containerName, runnerName := s.nameFn(jobID)
	spec := runner.Spec{
		ContainerName:     containerName,
		RegistrationToken: regTok,
		RunnerName:        runnerName,
		RepoURL:           s.cfg.GitHubWebBase + "/" + job.Repo,
		Labels:            job.Labels,
		Image:             s.cfg.RunnerImage,
	}

	// The job may have been claimed or cancelled while we fetched tokens.
	// JIT issuance creates a GitHub runner immediately. Require a queued
	// job before issuing it, then recheck after the credential round-trip.
	live, err := s.gh.WorkflowJob(drainCtx, instTok, job.Repo, jobID)
	var launchAttempted bool
	if s.cfg.RunnerUsesJITConfig && err == nil && !live.NotFound && live.Status == "queued" {
		if !s.reserveRunner(drainCtx, job, spec) {
			return
		}
		defer func() {
			if !launchAttempted {
				if err := s.store.UpdateRunnerStatus(drainCtx, containerName, "finished"); err != nil {
					s.log.Error("dispatch: UpdateRunnerStatus(finished) before JIT launch failed", "container", containerName, "err", err)
				}
			}
		}()
		spec.JITConfig, err = s.requestJITConfig(drainCtx, instTok, job.Repo, runnerName, spec.Labels)
		if err != nil {
			s.log.Error("dispatch: GenerateJITConfig failed", "job_id", jobID, "repo", job.Repo, "err", err)
			return
		}
		live, err = s.gh.WorkflowJob(drainCtx, instTok, job.Repo, jobID)
	}

	switch {
	case err != nil:
		if s.cfg.RunnerUsesJITConfig {
			s.log.Warn("dispatch: WorkflowJob check failed; deferring JIT launch", "job_id", jobID, "err", err)
			return
		}
		// A transient lookup failure should not stall the queue.
		s.log.Warn("dispatch: WorkflowJob check failed; proceeding optimistically", "job_id", jobID, "err", err)
	case live.NotFound:
		// Confirm a possibly transient 404 before cancelling the local job.
		s.log.Info("dispatch: GitHub returned 404 for job; confirming with retry", "job_id", jobID, "repo", job.Repo)
		confirmed, aborted := confirm404(drainCtx, s.gh, instTok, job.Repo, jobID, s.notFoundConfirmDelay)
		if aborted {
			s.log.Info("dispatch: 404 confirm aborted by ctx cancellation; abandoning launch", "job_id", jobID)
			return
		}
		if !confirmed {
			if s.cfg.RunnerUsesJITConfig {
				s.log.Info("dispatch: 404 not confirmed on retry; deferring JIT launch", "job_id", jobID)
				return
			}
			s.log.Info("dispatch: 404 not confirmed on retry; proceeding optimistically", "job_id", jobID)
			break
		}
		s.log.Info("dispatch: 404 confirmed; marking cancelled", "job_id", jobID, "repo", job.Repo)
		if cancelled, err := s.store.CancelJobIfPending(drainCtx, jobID); err != nil {
			s.log.Error("dispatch: CancelJobIfPending after 404 failed", "job_id", jobID, "err", err)
		} else if !cancelled {
			s.log.Info("dispatch: cancel was a no-op (job already terminal)", "job_id", jobID)
		}
		return
	case live.Status == "completed":
		conclusion := live.Conclusion
		if conclusion == "" {
			conclusion = "cancelled"
		}
		s.log.Info("dispatch: GitHub reports job completed; marking terminal",
			"job_id", jobID, "github_conclusion", conclusion)
		if completed, err := s.store.MarkJobCompleted(drainCtx, jobID, conclusion); err != nil {
			s.log.Error("dispatch: MarkJobCompleted after GitHub completed failed", "job_id", jobID, "err", err)
		} else if !completed {
			s.log.Info("dispatch: completed update was a no-op", "job_id", jobID)
		}
		return
	case live.Status != "queued":
		s.log.Info("dispatch: GitHub reports job no longer queued; aborting launch",
			"job_id", jobID, "github_status", live.Status, "github_conclusion", live.Conclusion)
		return
	}

	if !s.cfg.RunnerUsesJITConfig && !s.reserveRunner(drainCtx, job, spec) {
		return
	}
	launchAttempted = true
	if err := s.launchWithRetry(drainCtx, jobID, containerName, spec); err != nil {
		s.log.Error("dispatch: Launch failed", "job_id", jobID, "container", containerName, "err", err)
		if uerr := s.store.UpdateRunnerStatus(drainCtx, containerName, "finished"); uerr != nil {
			s.log.Error("dispatch: UpdateRunnerStatus(finished) after launch error failed", "container", containerName, "err", uerr)
		}
		return
	}

	// The guarded update preserves a binding already written by a webhook.
	if err := s.store.MarkJobDispatched(drainCtx, jobID); err != nil {
		// If this write fails, replay can launch a duplicate before GitHub binds the job.
		s.log.Error("dispatch: MarkJobDispatched after launch failed", "job_id", jobID, "err", err)
	}
	s.log.Info("dispatch: runner launched", "job_id", jobID, "container", containerName, "runner_name", runnerName)
}

func (s *Scheduler) launchWithRetry(ctx context.Context, jobID int64, containerName string, spec runner.Spec) error {
	// Even a failed launch might have consumed the single-use JIT config.
	// A subsequent dispatch gets a fresh name and credential.
	if s.cfg.RunnerUsesJITConfig {
		return s.runner.Launch(ctx, spec)
	}
	maxAttempts := s.launchRetryMax
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	backoff := s.launchRetryBackoff
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := s.runner.Launch(ctx, spec); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if attempt == maxAttempts {
			break
		}
		s.log.Warn("dispatch: Launch failed; retrying",
			"job_id", jobID,
			"container", containerName,
			"attempt", attempt,
			"max_attempts", maxAttempts,
			"backoff", backoff,
			"err", lastErr,
		)
		if !sleepContext(ctx, backoff) {
			return ctx.Err()
		}
		if backoff > 0 {
			backoff *= 2
		}
	}
	return fmt.Errorf("launch failed after %d attempt(s): %w", maxAttempts, lastErr)
}

// Callers that bypass main may have only the configured prefix.
func effectiveContainerPrefix(cfg *config.Config) string {
	if cfg.ContainerNamePrefix != "" {
		return cfg.ContainerNamePrefix
	}
	return cfg.RunnerNamePrefix
}

func newNameFn(prefix string) func(jobID int64) (string, string) {
	return func(jobID int64) (string, string) {
		var b [4]byte
		if _, err := rand.Read(b[:]); err != nil {
			name := fmt.Sprintf("%s%d-%d", prefix, jobID, time.Now().UnixNano())
			return name, name
		}
		name := fmt.Sprintf("%s%d-%s", prefix, jobID, hex.EncodeToString(b[:]))
		return name, name
	}
}

// confirm404 treats a second 404 or an authorization failure as confirmation.
// Cancellation aborts dispatch. Other outcomes allow launch.
func confirm404(ctx context.Context, gh GitHubClient, instTok, repo string, jobID int64, delay time.Duration) (confirmed, aborted bool) {
	if delay > 0 {
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			return false, true
		case <-t.C:
		}
	}
	if ctx.Err() != nil {
		return false, true
	}
	live, err := gh.WorkflowJob(ctx, instTok, repo, jobID)
	if err != nil {
		if ctx.Err() != nil {
			return false, true
		}
		return false, false
	}
	return live.NotFound || live.AuthFailed, false
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer func() {
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
	}()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Package reconciler checks stored runners against Docker and GitHub.
// It releases capacity held by missing containers and recovers job
// completions missed by the webhook handler.
package reconciler

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/muhac/actions-runner-pool/internal/github"
	"github.com/muhac/actions-runner-pool/internal/store"
)

// DefaultContainerNamePrefix is the fallback when no instance prefix is supplied.
const DefaultContainerNamePrefix = "gharp-"

// Docker supplies container state and removal operations.
type Docker interface {
	// Inspect counts stopped containers as present.
	Inspect(ctx context.Context, containerName string) (exists bool, err error)
	// ListByPrefix includes containers in any state.
	ListByPrefix(ctx context.Context, prefix string) ([]ContainerInfo, error)
	// ForceRemove succeeds if the container is already gone.
	ForceRemove(ctx context.Context, containerName string) error
}

// ContainerInfo uses a zero CreatedAt when Docker's timestamp cannot be parsed.
type ContainerInfo struct {
	Name      string
	CreatedAt time.Time
}

// Store provides runner, installation and job state for reconciliation.
type Store interface {
	ListActiveRunners(ctx context.Context) ([]*store.Runner, error)
	UpdateRunnerStatus(ctx context.Context, containerName, status string) error
	GetAppConfig(ctx context.Context) (*store.AppConfig, error)
	ListAllInstallationRepos(ctx context.Context) ([]store.RepoInstallation, error)
	ListJobs(ctx context.Context, f store.JobListFilter) ([]*store.Job, error)
	MarkJobCompleted(ctx context.Context, jobID int64, conclusion string) (bool, error)
}

// GitHubClient provides repository runner and workflow job operations.
type GitHubClient interface {
	AppJWT(pem []byte, appID int64) (string, error)
	InstallationToken(ctx context.Context, jwt string, installationID int64) (string, error)
	ListRepoRunners(ctx context.Context, installationToken, repoFullName string) ([]github.RepoRunner, error)
	DeleteRepoRunner(ctx context.Context, installationToken, repoFullName string, runnerID int64) error
	WorkflowJob(ctx context.Context, installationToken, repoFullName string, jobID int64) (*github.WorkflowJobStatus, error)
}

// Reconciler reconciles the local runner table and container state with GitHub's runner registry.
type Reconciler struct {
	store               Store
	docker              Docker
	gh                  GitHubClient // nil disables the GitHub-side sweep
	log                 *slog.Logger
	period              time.Duration
	githubSweepPeriod   time.Duration
	grace               time.Duration
	maxLifetime         time.Duration
	containerNamePrefix string
	// userPrefix omits the instance ID for targeted cleanup of legacy workdirs.
	userPrefix         string
	workdirRoot        string
	workdirSweepPeriod time.Duration
	workdirGrace       time.Duration
	maintenanceCmd     []string
	maintenancePeriod  time.Duration
	nowFn              func() time.Time
}

// New scopes orphan sweeps to containerNamePrefix. A nil GitHub client
// disables remote checks and an empty workdirRoot disables filesystem cleanup.
func New(st Store, dk Docker, gh GitHubClient, log *slog.Logger, maxLifetime time.Duration, containerNamePrefix, userPrefix, workdirRoot string, maintenanceCmd []string, maintenancePeriod time.Duration) *Reconciler {
	if containerNamePrefix == "" {
		containerNamePrefix = DefaultContainerNamePrefix
	}
	if userPrefix == "" {
		userPrefix = containerNamePrefix
	}
	workdirRoot = strings.TrimSpace(workdirRoot)
	return &Reconciler{
		store:  st,
		docker: dk,
		gh:     gh,
		log:    log,
		period: 60 * time.Second,
		// Limit API calls independently of the faster Docker checks.
		githubSweepPeriod: 5 * time.Minute,
		// A container may start between the database snapshot and docker ps.
		grace:               30 * time.Second,
		maxLifetime:         maxLifetime,
		containerNamePrefix: containerNamePrefix,
		userPrefix:          userPrefix,
		workdirRoot:         workdirRoot,
		workdirSweepPeriod:  5 * time.Minute,
		workdirGrace:        5 * time.Minute,
		maintenanceCmd:      maintenanceCmd,
		maintenancePeriod:   maintenancePeriod,
		nowFn:               time.Now,
	}
}

// Run keeps Docker cleanup independent of slower GitHub, workdir and
// maintenance operations. It returns ctx.Err() on shutdown.
func (r *Reconciler) Run(ctx context.Context) error {
	r.Reconcile(ctx)
	if r.gh != nil {
		go r.runGitHubSweeper(ctx)
	}
	if r.workdirRoot != "" {
		go r.runWorkdirSweeper(ctx)
	}
	if len(r.maintenanceCmd) > 0 && r.maintenancePeriod > 0 {
		go r.runMaintenanceSweeper(ctx)
	}
	t := time.NewTicker(r.period)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			r.Reconcile(ctx)
		}
	}
}

func (r *Reconciler) runWorkdirSweeper(ctx context.Context) {
	r.sweepOrphanWorkdirs(ctx)
	t := time.NewTicker(r.workdirSweepPeriod)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.sweepOrphanWorkdirs(ctx)
		}
	}
}

func (r *Reconciler) runGitHubSweeper(ctx context.Context) {
	r.sweepGitHubGhostRunners(ctx)
	r.sweepStaleInProgressJobs(ctx)
	t := time.NewTicker(r.githubSweepPeriod)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.sweepGitHubGhostRunners(ctx)
			r.sweepStaleInProgressJobs(ctx)
		}
	}
}

// Reconcile checks active rows before removing unclaimed containers.
func (r *Reconciler) Reconcile(ctx context.Context) {
	known, ghostFinished, lifetimeReaped := r.sweepGhostRunners(ctx)
	orphans := r.sweepOrphanContainers(ctx, known)
	r.log.Debug("reconciler: tick complete",
		"active", len(known),
		"ghosts_cleared", ghostFinished,
		"lifetime_reaped", lifetimeReaped,
		"orphans_removed", orphans,
	)
}

// sweepGhostRunners returns the names the orphan sweep must preserve.
func (r *Reconciler) sweepGhostRunners(ctx context.Context) (alive map[string]struct{}, ghostFinished, lifetimeReaped int) {
	alive = map[string]struct{}{}
	rows, err := r.store.ListActiveRunners(ctx)
	if err != nil {
		r.log.Error("reconciler: ListActiveRunners failed", "err", err)
		return alive, 0, 0
	}
	now := r.nowFn()
	for _, row := range rows {
		exists, err := r.docker.Inspect(ctx, row.ContainerName)
		if err != nil {
			// An inspection error is insufficient evidence to release capacity.
			r.log.Warn("reconciler: docker inspect failed; leaving row alone", "container", row.ContainerName, "err", err)
			alive[row.ContainerName] = struct{}{}
			continue
		}
		if !exists {
			if err := r.store.UpdateRunnerStatus(ctx, row.ContainerName, "finished"); err != nil {
				r.log.Error("reconciler: UpdateRunnerStatus(finished) failed", "container", row.ContainerName, "err", err)
				continue
			}
			r.cleanupRunnerWorkdir(row.ContainerName)
			r.log.Info("reconciler: ghost runner cleared", "container", row.ContainerName, "runner_name", row.RunnerName, "repo", row.Repo)
			ghostFinished++
			continue
		}
		// The lifetime limit also applies to busy runners.
		age := now.Sub(row.StartedAt)
		if r.maxLifetime > 0 && age > r.maxLifetime {
			r.log.Info("reconciler: runner exceeded max lifetime; force-removing",
				"container", row.ContainerName, "runner_name", row.RunnerName, "repo", row.Repo, "age", age, "max_lifetime", r.maxLifetime)
			if err := r.docker.ForceRemove(ctx, row.ContainerName); err != nil {
				// Keep the slot occupied while the container may still be running.
				r.log.Error("reconciler: ForceRemove (lifetime) failed; leaving row alone", "container", row.ContainerName, "err", err)
				alive[row.ContainerName] = struct{}{}
				continue
			}
			if err := r.store.UpdateRunnerStatus(ctx, row.ContainerName, "finished"); err != nil {
				r.log.Error("reconciler: UpdateRunnerStatus(finished) after lifetime reap failed", "container", row.ContainerName, "err", err)
			}
			r.cleanupRunnerWorkdir(row.ContainerName)
			lifetimeReaped++
			continue
		}
		alive[row.ContainerName] = struct{}{}
	}
	return alive, ghostFinished, lifetimeReaped
}

// Apply grace per container so continuous dispatch cannot postpone
// cleanup of older orphans indefinitely.
func (r *Reconciler) sweepOrphanContainers(ctx context.Context, known map[string]struct{}) (removed int) {
	cs, err := r.docker.ListByPrefix(ctx, r.containerNamePrefix)
	if err != nil {
		r.log.Error("reconciler: ListByPrefix failed", "err", err)
		return 0
	}
	if len(cs) == 0 {
		return 0
	}
	now := r.nowFn()
	for _, c := range cs {
		if !strings.HasPrefix(c.Name, r.containerNamePrefix) {
			continue // belt-and-suspenders; ListByPrefix already filtered
		}
		if _, ok := known[c.Name]; ok {
			continue
		}
		// Unknown creation times bypass the grace period.
		if !c.CreatedAt.IsZero() && now.Sub(c.CreatedAt) < r.grace {
			r.log.Debug("reconciler: deferring orphan removal during grace window", "container", c.Name, "age", now.Sub(c.CreatedAt))
			continue
		}
		if err := r.docker.ForceRemove(ctx, c.Name); err != nil {
			r.log.Error("reconciler: ForceRemove failed", "container", c.Name, "err", err)
			continue
		}
		r.cleanupRunnerWorkdir(c.Name)
		r.log.Info("reconciler: orphan container removed", "container", c.Name)
		removed++
	}
	return removed
}

func (r *Reconciler) cleanupRunnerWorkdir(containerName string) {
	if r.workdirRoot == "" {
		return
	}
	// Legacy rows predate instance IDs. Only targeted cleanup uses the broader prefix.
	if !strings.HasPrefix(containerName, r.userPrefix) {
		return
	}
	root := filepath.Clean(r.workdirRoot)
	target := filepath.Clean(filepath.Join(root, containerName))
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		r.log.Warn("reconciler: refusing unsafe workdir cleanup target", "container", containerName, "target", target, "err", err)
		return
	}
	if err := os.RemoveAll(target); err != nil {
		r.log.Warn("reconciler: workdir cleanup failed", "container", containerName, "path", target, "err", err)
	}
}

func (r *Reconciler) sweepOrphanWorkdirs(ctx context.Context) (removed int) {
	if r.workdirRoot == "" {
		return 0
	}
	entries, err := os.ReadDir(r.workdirRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		r.log.Warn("reconciler: failed to list workdir root", "root", r.workdirRoot, "err", err)
		return 0
	}
	now := r.nowFn()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, r.containerNamePrefix) {
			continue
		}
		exists, err := r.docker.Inspect(ctx, name)
		if err != nil {
			r.log.Warn("reconciler: docker inspect failed during workdir sweep", "container", name, "err", err)
			continue
		}
		if exists {
			continue
		}
		info, err := e.Info()
		if err != nil {
			r.log.Warn("reconciler: failed to stat workdir entry", "container", name, "err", err)
			continue
		}
		if now.Sub(info.ModTime()) < r.workdirGrace {
			continue
		}
		r.cleanupRunnerWorkdir(name)
		removed++
	}
	if removed > 0 {
		r.log.Info("reconciler: orphan workdirs removed", "count", removed, "root", r.workdirRoot)
	}
	return removed
}

// Check every mapped repository, including idle ones where no local
// runner row remains to point to a stale GitHub registration.
func (r *Reconciler) sweepGitHubGhostRunners(ctx context.Context) {
	if r.gh == nil {
		return
	}
	repos, err := r.store.ListAllInstallationRepos(ctx)
	if err != nil {
		r.log.Error("reconciler/github: ListAllInstallationRepos failed", "err", err)
		return
	}
	if len(repos) == 0 {
		r.log.Debug("reconciler/github: no installed repos; skipping sweep")
		return
	}

	rows, err := r.store.ListActiveRunners(ctx)
	if err != nil {
		r.log.Error("reconciler/github: ListActiveRunners failed", "err", err)
		return
	}
	known := map[string]map[string]struct{}{}
	for _, row := range rows {
		set, ok := known[row.Repo]
		if !ok {
			set = map[string]struct{}{}
			known[row.Repo] = set
		}
		set[row.RunnerName] = struct{}{}
	}

	appCfg, err := r.store.GetAppConfig(ctx)
	if err != nil {
		r.log.Error("reconciler/github: GetAppConfig failed; skipping sweep", "err", err)
		return
	}
	if appCfg == nil {
		r.log.Debug("reconciler/github: app config not set; skipping sweep")
		return
	}
	jwt, err := r.gh.AppJWT(appCfg.PEM, appCfg.AppID)
	if err != nil {
		r.log.Error("reconciler/github: AppJWT failed; skipping sweep", "err", err)
		return
	}

	tokens := map[int64]string{}
	totalDeleted := 0
	for _, ri := range repos {
		tok, ok := tokens[ri.InstallationID]
		if !ok {
			tok, err = r.gh.InstallationToken(ctx, jwt, ri.InstallationID)
			if err != nil {
				r.log.Error("reconciler/github: InstallationToken failed", "repo", ri.Repo, "installation_id", ri.InstallationID, "err", err)
				continue
			}
			tokens[ri.InstallationID] = tok
		}
		runners, err := r.gh.ListRepoRunners(ctx, tok, ri.Repo)
		if err != nil {
			r.log.Error("reconciler/github: ListRepoRunners failed", "repo", ri.Repo, "err", err)
			continue
		}
		ours := known[ri.Repo] // nil set is fine — no active rows for this repo
		var candidates []github.RepoRunner
		for _, gr := range runners {
			if !strings.HasPrefix(gr.Name, r.containerNamePrefix) {
				continue
			}
			if _, mine := ours[gr.Name]; mine {
				continue
			}
			// Avoid interrupting a job even if the local snapshot missed it.
			if gr.Busy {
				r.log.Debug("reconciler/github: skipping busy ghost runner", "repo", ri.Repo, "runner", gr.Name)
				continue
			}
			candidates = append(candidates, gr)
		}
		if len(candidates) == 0 {
			continue
		}
		// A runner may have started during the API call. Recheck once per
		// repository with candidates before deleting any registrations.
		freshNames, err := r.activeRunnerNames(ctx, ri.Repo)
		if err != nil {
			r.log.Error("reconciler/github: ListActiveRunners recheck failed; skipping repo", "repo", ri.Repo, "err", err)
			continue
		}
		for _, gr := range candidates {
			if _, stillActive := freshNames[gr.Name]; stillActive {
				r.log.Debug("reconciler/github: skipping runner found during active recheck", "repo", ri.Repo, "runner", gr.Name)
				continue
			}
			if err := r.gh.DeleteRepoRunner(ctx, tok, ri.Repo, gr.ID); err != nil {
				r.log.Error("reconciler/github: DeleteRepoRunner failed", "repo", ri.Repo, "runner_id", gr.ID, "runner_name", gr.Name, "err", err)
				continue
			}
			r.log.Info("reconciler/github: deregistered ghost runner", "repo", ri.Repo, "runner_id", gr.ID, "runner_name", gr.Name)
			totalDeleted++
		}
	}
	r.log.Debug("reconciler/github: sweep complete",
		"repos", len(repos), "deleted", totalDeleted)
}

func (r *Reconciler) activeRunnerNames(ctx context.Context, repo string) (map[string]struct{}, error) {
	rows, err := r.store.ListActiveRunners(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]struct{}{}
	for _, row := range rows {
		if row.Repo == repo {
			out[row.RunnerName] = struct{}{}
		}
	}
	return out, nil
}

// ListJobs returns newest updates first. Older stale jobs can fall
// outside this window when more than 500 jobs remain in progress.
const staleInProgressListLimit = 500

// Replay excludes in_progress jobs. Check old rows against GitHub in
// case a completion event was lost. MarkJobCompleted preserves the first
// conclusion if a webhook arrives during the lookup.
func (r *Reconciler) sweepStaleInProgressJobs(ctx context.Context) {
	if r.gh == nil || r.maxLifetime <= 0 {
		return
	}
	jobs, err := r.store.ListJobs(ctx, store.JobListFilter{
		Statuses: []string{"in_progress"},
		Limit:    staleInProgressListLimit,
	})
	if err != nil {
		r.log.Error("reconciler/github: ListJobs(in_progress) failed", "err", err)
		return
	}
	if len(jobs) == 0 {
		return
	}
	now := r.nowFn()
	stale := make([]*store.Job, 0, len(jobs))
	for _, j := range jobs {
		if now.Sub(j.UpdatedAt) >= r.maxLifetime {
			stale = append(stale, j)
		}
	}
	if len(stale) == 0 {
		return
	}

	repos, err := r.store.ListAllInstallationRepos(ctx)
	if err != nil {
		r.log.Error("reconciler/github: ListAllInstallationRepos failed; skipping stale in_progress sweep", "err", err)
		return
	}
	repoToInstall := make(map[string]int64, len(repos))
	for _, ri := range repos {
		repoToInstall[ri.Repo] = ri.InstallationID
	}

	appCfg, err := r.store.GetAppConfig(ctx)
	if err != nil {
		r.log.Error("reconciler/github: GetAppConfig failed; skipping stale in_progress sweep", "err", err)
		return
	}
	if appCfg == nil {
		r.log.Debug("reconciler/github: app config not set; skipping stale in_progress sweep")
		return
	}
	jwt, err := r.gh.AppJWT(appCfg.PEM, appCfg.AppID)
	if err != nil {
		r.log.Error("reconciler/github: AppJWT failed; skipping stale in_progress sweep", "err", err)
		return
	}

	tokens := map[int64]string{}
	// Avoid repeating a failed token request for every job in the installation.
	failedInstalls := map[int64]struct{}{}
	fixed := 0
	for _, j := range stale {
		instID, ok := repoToInstall[j.Repo]
		if !ok {
			r.log.Warn("reconciler/github: stale in_progress job has no installation; leaving",
				"job_id", j.ID, "repo", j.Repo, "age", now.Sub(j.UpdatedAt))
			continue
		}
		if _, failed := failedInstalls[instID]; failed {
			r.log.Debug("reconciler/github: skipping job — token mint already failed this tick",
				"job_id", j.ID, "repo", j.Repo, "installation_id", instID)
			continue
		}
		tok, ok := tokens[instID]
		if !ok {
			tok, err = r.gh.InstallationToken(ctx, jwt, instID)
			if err != nil {
				r.log.Error("reconciler/github: InstallationToken failed; skipping installation this tick",
					"job_id", j.ID, "repo", j.Repo, "installation_id", instID, "err", err)
				failedInstalls[instID] = struct{}{}
				continue
			}
			tokens[instID] = tok
		}
		live, err := r.gh.WorkflowJob(ctx, tok, j.Repo, j.ID)
		if err != nil {
			r.log.Warn("reconciler/github: WorkflowJob failed; leaving stale row",
				"job_id", j.ID, "repo", j.Repo, "err", err)
			continue
		}
		switch {
		case live.NotFound:
			if _, err := r.store.MarkJobCompleted(ctx, j.ID, "cancelled"); err != nil {
				r.log.Error("reconciler/github: MarkJobCompleted(cancelled) failed",
					"job_id", j.ID, "err", err)
				continue
			}
			r.log.Info("reconciler/github: stale in_progress reconciled (NotFound)",
				"job_id", j.ID, "repo", j.Repo, "age", now.Sub(j.UpdatedAt))
			fixed++
		case live.AuthFailed:
			// Access may have been revoked. The client reports recognized rate
			// limits separately so those jobs stay eligible for the next sweep.
			if _, err := r.store.MarkJobCompleted(ctx, j.ID, "cancelled"); err != nil {
				r.log.Error("reconciler/github: MarkJobCompleted(cancelled) after AuthFailed failed",
					"job_id", j.ID, "err", err)
				continue
			}
			r.log.Info("reconciler/github: stale in_progress reconciled (AuthFailed)",
				"job_id", j.ID, "repo", j.Repo, "age", now.Sub(j.UpdatedAt))
			fixed++
		case live.Status == "completed":
			concl := live.Conclusion
			if concl == "" {
				concl = "neutral"
			}
			if _, err := r.store.MarkJobCompleted(ctx, j.ID, concl); err != nil {
				r.log.Error("reconciler/github: MarkJobCompleted failed",
					"job_id", j.ID, "err", err)
				continue
			}
			r.log.Info("reconciler/github: stale in_progress reconciled",
				"job_id", j.ID, "repo", j.Repo, "conclusion", concl, "age", now.Sub(j.UpdatedAt))
			fixed++
		default:
			r.log.Debug("reconciler/github: stale in_progress still running on GitHub; leaving",
				"job_id", j.ID, "repo", j.Repo, "gh_status", live.Status, "age", now.Sub(j.UpdatedAt))
		}
	}
	if fixed > 0 {
		r.log.Info("reconciler/github: stale in_progress sweep complete",
			"candidates", len(stale), "fixed", fixed)
	} else {
		r.log.Debug("reconciler/github: stale in_progress sweep complete",
			"candidates", len(stale), "fixed", fixed)
	}
}

func (r *Reconciler) runMaintenanceSweeper(ctx context.Context) {
	t := time.NewTicker(r.maintenancePeriod)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.runMaintenanceCommand(ctx)
		}
	}
}

func (r *Reconciler) runMaintenanceCommand(ctx context.Context) {
	if len(r.maintenanceCmd) == 0 {
		return
	}
	cmd := exec.CommandContext(ctx, r.maintenanceCmd[0], r.maintenanceCmd[1:]...) //nolint:gosec // user-supplied, intentional
	out, err := cmd.CombinedOutput()
	output := string(out)
	if err != nil {
		r.log.Warn("reconciler: maintenance command failed",
			"cmd", r.maintenanceCmd, "err", err, "output", output)
		return
	}
	r.log.Info("reconciler: maintenance command succeeded",
		"cmd", r.maintenanceCmd, "output", output)
}

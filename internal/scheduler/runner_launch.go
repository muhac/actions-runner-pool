package scheduler

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/muhac/actions-runner-pool/internal/runner"
	"github.com/muhac/actions-runner-pool/internal/store"
)

func (s *Scheduler) requestJITConfig(ctx context.Context, installationToken, fullRepo, name, labels string) (string, error) {
	// The caller reserves the runner row first so the GitHub ghost sweep
	// recognizes the offline registration while the runner starts.
	owner, repo, ok := strings.Cut(fullRepo, "/")
	if !ok {
		return "", errors.New("generate JIT config: invalid repository")
	}
	runnerLabels := strings.Split(labels, ",")
	for _, label := range runnerLabels {
		if strings.TrimSpace(label) == "" {
			return "", errors.New("generate JIT config: empty runner label")
		}
	}
	return s.gh.GenerateJITConfig(ctx, installationToken, owner, repo, name,
		s.cfg.RunnerGroupID, runnerLabels, "_work")
}

// A crash between reservation and launch leaves a starting row for the
// reconciler. For JIT this also protects the offline GitHub registration.
func (s *Scheduler) reserveRunner(ctx context.Context, job *store.Job, spec runner.Spec) bool {
	if err := s.store.InsertRunner(ctx, &store.Runner{
		ContainerName: spec.ContainerName,
		Repo:          job.Repo,
		RunnerName:    spec.RunnerName,
		Labels:        spec.Labels,
		Status:        "starting",
		StartedAt:     time.Now(),
	}); err != nil {
		s.log.Error("dispatch: InsertRunner failed", "job_id", job.ID, "err", err)
		return false
	}
	return true
}

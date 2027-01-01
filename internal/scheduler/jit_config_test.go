package scheduler

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/muhac/actions-runner-pool/internal/github"
	"github.com/muhac/actions-runner-pool/internal/store"
)

type jitGitHub struct {
	*spyGH
	mint func(context.Context, string, string, string, string, int64, []string, string) (string, error)
}

func (g *jitGitHub) GenerateJITConfig(ctx context.Context, token, owner, repo, name string, group int64, labels []string, folder string) (string, error) {
	return g.mint(ctx, token, owner, repo, name, group, labels, folder)
}

func TestDispatchJITConfig(t *testing.T) {
	const secret = "fake-encoded-JIT-credential"
	const repoName = "owner/repo"
	labels := []string{"self-hosted", "Windows", "X64", "gharp-ci-job-v1-123-456-1-check-0"}
	for _, tc := range []struct {
		name                string
		jit                 bool
		mintErr             error
		launchErr           error
		completedDuringMint bool
	}{
		{name: "dynamic labels", jit: true},
		{name: "GitHub failure", jit: true, mintErr: errors.New("generate JIT config: status 422")},
		{name: "launch failure", jit: true, launchErr: errors.New("runner command exited during launch")},
		{name: "job completed during mint", jit: true, completedDuringMint: true},
		{name: "registration token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := newStoreT(t)
			seedAppConfig(t, st)
			seedInstallation(t, st, 999, repoName)
			_, err := st.InsertJobIfNew(ctx, &store.Job{
				ID: 1, Repo: repoName, Action: "queued", Labels: strings.Join(labels, ","),
				DedupeKey: repoName + "/1", Status: "pending",
			})
			if err != nil {
				t.Fatal(err)
			}
			ln := &spyLauncher{err: tc.launchErr}
			var requests int
			gh := &jitGitHub{spyGH: &spyGH{}}
			gh.mint = func(ctx context.Context, token, owner, repo, name string, group int64, gotLabels []string, folder string) (string, error) {
				requests++
				if gh.wfJobCalls.Load() != 1 {
					t.Error("JIT issuance must follow the initial live job check")
				}
				if token != "inst-token" || owner+"/"+repo != repoName || name != "test-runner" || group != 23 || folder != "_work" || !slices.Equal(gotLabels, labels) {
					t.Error("unexpected JIT request")
				}
				rows, err := st.ListActiveRunners(ctx)
				if err != nil || len(rows) != 1 || rows[0].RunnerName != name {
					t.Error("JIT registration must have a local reservation")
				}
				if tc.mintErr != nil {
					return "", tc.mintErr
				}
				if tc.completedDuringMint {
					gh.wfJobReply = &github.WorkflowJobStatus{Status: "completed", Conclusion: "cancelled"}
				}
				return secret, nil
			}
			cfg := newCfg(4)
			cfg.RunnerUsesJITConfig, cfg.RunnerGroupID = tc.jit, 23
			s := newTestScheduler(t, cfg, st, gh, ln)
			var logs bytes.Buffer
			s.log = slog.New(slog.NewTextHandler(&logs, nil))
			s.dispatch(ctx, 1)
			if strings.Contains(logs.String(), secret) {
				t.Fatal("scheduler logged the JIT credential")
			}
			if tc.jit {
				if requests != 1 || gh.regCalls.Load() != 0 {
					t.Fatalf("JIT requests = %d, registration token requests = %d", requests, gh.regCalls.Load())
				}
			} else if requests != 0 || gh.regCalls.Load() != 1 || ln.lastSpec.RegistrationToken != "reg-token" || ln.lastSpec.JITConfig != "" {
				t.Fatal("legacy runner did not receive only the registration token")
			}
			if tc.mintErr != nil || tc.completedDuringMint {
				if ln.calls.Load() != 0 {
					t.Fatal("launched without a credential or a queued job")
				}
			} else if ln.calls.Load() != 1 {
				t.Fatal("expected exactly one launch attempt")
			} else if tc.jit && (ln.lastSpec.JITConfig != secret || ln.lastSpec.RegistrationToken != "" || ln.lastSpec.RunnerName != "test-runner") {
				t.Fatal("launch spec does not match the JIT request")
			}
			if tc.mintErr != nil || tc.launchErr != nil || tc.completedDuringMint {
				count, err := st.ActiveRunnerCount(ctx)
				if err != nil || count != 0 {
					t.Fatalf("failed launch retained %d active slots: %v", count, err)
				}
				wantStatus := "pending"
				if tc.completedDuringMint {
					wantStatus = "completed"
				}
				job, err := st.GetJob(ctx, 1)
				if err != nil || job == nil || job.Status != wantStatus {
					t.Fatalf("job must remain %s after JIT launch is abandoned", wantStatus)
				}
			}
		})
	}
}

func TestDispatchSkipsJITIssuance(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        string
		notFound      bool
		queuedOnRetry bool
		workflowError error
		labels        string
		wantJobStatus string
	}{
		{name: "completed", status: "completed", labels: "Windows", wantJobStatus: "completed"},
		{name: "in progress", status: "in_progress", labels: "Windows", wantJobStatus: "pending"},
		{name: "not found", notFound: true, labels: "Windows", wantJobStatus: "completed"},
		{name: "unconfirmed not found", notFound: true, queuedOnRetry: true, labels: "Windows", wantJobStatus: "pending"},
		{name: "lookup failed", workflowError: errors.New("upstream unavailable"), labels: "Windows", wantJobStatus: "pending"},
		{name: "missing labels", status: "queued", wantJobStatus: "pending"},
		{name: "blank label", status: "queued", labels: "Windows, ,X64", wantJobStatus: "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := newStoreT(t)
			const repo = "owner/repo"
			seedAppConfig(t, st)
			seedInstallation(t, st, 999, repo)
			_, err := st.InsertJobIfNew(ctx, &store.Job{
				ID: 1, Repo: repo, Action: "queued", Labels: tc.labels,
				DedupeKey: repo + "/1", Status: "pending",
			})
			if err != nil {
				t.Fatal(err)
			}
			// The spy rejects every JIT mint call. This also tests that no
			// registration-token fallback is attempted.
			gh := &spyGH{
				wfJobReply: &github.WorkflowJobStatus{Status: tc.status, NotFound: tc.notFound},
				wfJobErr:   tc.workflowError,
			}
			if tc.queuedOnRetry {
				gh.wfJobReplies = []*github.WorkflowJobStatus{gh.wfJobReply, {Status: "queued"}}
			}
			cfg := newCfg(4)
			cfg.RunnerUsesJITConfig, cfg.RunnerGroupID = true, 1
			ln := &spyLauncher{}
			s := newTestScheduler(t, cfg, st, gh, ln)
			s.dispatch(ctx, 1)
			if gh.wfJobCalls.Load() == 0 || gh.regCalls.Load() != 0 || ln.calls.Load() != 0 {
				t.Fatal("dispatch must check the job and stop before launching without a JIT credential")
			}
			if count, err := st.ActiveRunnerCount(ctx); err != nil || count != 0 {
				t.Fatalf("unexpected active runner count %d, err: %v", count, err)
			}
			job, err := st.GetJob(ctx, 1)
			if err != nil || job == nil || job.Status != tc.wantJobStatus {
				t.Fatalf("wanted job status %s, got %v, err: %v", tc.wantJobStatus, job, err)
			}
			if tc.notFound && !tc.queuedOnRetry && job.Conclusion != "cancelled" {
				t.Fatalf("wanted cancelled conclusion, got %s", job.Conclusion)
			}
		})
	}
}

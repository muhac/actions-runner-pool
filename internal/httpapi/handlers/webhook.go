package handlers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/muhac/actions-runner-pool/internal/config"
	"github.com/muhac/actions-runner-pool/internal/scheduler"
	"github.com/muhac/actions-runner-pool/internal/store"
)

type jobEnqueuer interface {
	Enqueue(jobID int64)
}

// WebhookHandler handles GitHub webhook events.
type WebhookHandler struct {
	Cfg       *config.Config
	Store     store.Store
	Scheduler jobEnqueuer
	Log       *slog.Logger
}

// Bound memory use before signature verification.
const maxWebhookBodyBytes = 1 << 20 // 1 MiB

// Post authenticates the raw body before decoding GitHub events.
func (h *WebhookHandler) Post(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxWebhookBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	defer func() { _ = r.Body.Close() }()

	cfg, err := h.Store.GetAppConfig(r.Context())
	if err != nil {
		h.logError("load app config for webhook", err)
		http.Error(w, "internal", http.StatusInternalServerError)
		return
	}
	if cfg == nil {
		http.Error(w, "app not configured", http.StatusServiceUnavailable)
		return
	}
	if !verifySignature(cfg.WebhookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}

	switch r.Header.Get("X-GitHub-Event") {
	case "ping":
		w.WriteHeader(http.StatusOK)
	case "installation":
		h.handleInstallation(w, r, body)
	case "installation_repositories":
		h.handleInstallationRepositories(w, r, body)
	case "workflow_job":
		h.handleWorkflowJob(w, r, body)
	default:
		w.WriteHeader(http.StatusOK)
	}
}

func verifySignature(secret string, body []byte, header string) bool {
	// An empty HMAC key would let anyone sign a delivery.
	if secret == "" {
		return false
	}
	if !strings.HasPrefix(header, "sha256=") {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(header), []byte(expected))
}

type installationEvent struct {
	Action       string `json:"action"`
	Installation struct {
		ID      int64 `json:"id"`
		Account struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"account"`
	} `json:"installation"`
	Repositories []struct {
		FullName string `json:"full_name"`
	} `json:"repositories"`
}

func (h *WebhookHandler) handleInstallation(w http.ResponseWriter, r *http.Request, body []byte) {
	var ev installationEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "decode installation event", http.StatusBadRequest)
		return
	}

	switch ev.Action {
	case "created":
		if err := h.Store.UpsertInstallation(r.Context(), &store.Installation{
			ID:           ev.Installation.ID,
			AccountID:    ev.Installation.Account.ID,
			AccountLogin: ev.Installation.Account.Login,
			AccountType:  ev.Installation.Account.Type,
		}); err != nil {
			h.logError("upsert installation", err)
		}
		for _, repo := range ev.Repositories {
			if err := h.Store.UpsertRepoInstallation(r.Context(), repo.FullName, ev.Installation.ID); err != nil {
				h.logError("upsert repo->installation", err)
			}
		}
	case "deleted":
		// Drop the mapping before cancelling jobs so dispatch sees the removal
		// even for jobs missed by the cancellation query. Report failures so
		// operators can identify and redeliver incomplete removals.
		var failed bool
		for _, repo := range ev.Repositories {
			if err := h.Store.RemoveRepoInstallation(r.Context(), repo.FullName); err != nil {
				h.logError("remove repo->installation after installation deleted", err)
				failed = true
				continue
			}
			n, err := h.Store.CancelPendingJobsForRepo(r.Context(), repo.FullName)
			if err != nil {
				h.logError("cancel pending jobs after installation deleted", err)
				failed = true
				continue
			}
			if n > 0 && h.Log != nil {
				h.Log.Info("installation deleted: cancelled pending jobs", "repo", repo.FullName, "cancelled", n)
			}
		}
		if failed {
			http.Error(w, "store unavailable", http.StatusServiceUnavailable)
			return
		}
		if h.Log != nil {
			h.Log.Info("installation deleted", "installation_id", ev.Installation.ID, "repos", len(ev.Repositories))
		}
	}
	w.WriteHeader(http.StatusOK)
}

type installationRepositoriesEvent struct {
	Action       string `json:"action"` // added | removed
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	RepositoriesAdded []struct {
		FullName string `json:"full_name"`
	} `json:"repositories_added"`
	RepositoriesRemoved []struct {
		FullName string `json:"full_name"`
	} `json:"repositories_removed"`
}

func (h *WebhookHandler) handleInstallationRepositories(w http.ResponseWriter, r *http.Request, body []byte) {
	var ev installationRepositoriesEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "decode installation_repositories event", http.StatusBadRequest)
		return
	}
	for _, repo := range ev.RepositoriesAdded {
		if err := h.Store.UpsertRepoInstallation(r.Context(), repo.FullName, ev.Installation.ID); err != nil {
			h.logError("upsert repo->installation", err)
		}
	}
	var removeFailed bool
	for _, repo := range ev.RepositoriesRemoved {
		// Keep the same removal order as installation deletion.
		if err := h.Store.RemoveRepoInstallation(r.Context(), repo.FullName); err != nil {
			h.logError("remove repo->installation", err)
			removeFailed = true
			continue
		}
		n, err := h.Store.CancelPendingJobsForRepo(r.Context(), repo.FullName)
		if err != nil {
			h.logError("cancel pending jobs after repo removed", err)
			removeFailed = true
			continue
		}
		if n > 0 && h.Log != nil {
			h.Log.Info("repo removed from installation: cancelled pending jobs", "repo", repo.FullName, "cancelled", n)
		}
	}
	if removeFailed {
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (h *WebhookHandler) handleWorkflowJob(w http.ResponseWriter, r *http.Request, body []byte) {
	var ev scheduler.WorkflowJobEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "decode workflow_job event", http.StatusBadRequest)
		return
	}

	if !labelsMatch(ev.WorkflowJob.Labels, h.Cfg.RunnerLabelSet, h.Cfg.RunnerDynamicLabelPrefixes) {
		w.WriteHeader(http.StatusOK)
		return
	}

	switch ev.Action {
	case "queued":
		if !h.publicRepoAllowed(ev.Repository) {
			if h.Log != nil {
				h.Log.Warn("webhook: public repo dropped",
					"repo", ev.Repository.FullName,
					"job_id", ev.WorkflowJob.ID,
					"action", ev.Action,
				)
			}
			w.WriteHeader(http.StatusOK)
			return
		}

		// Refresh the mapping if the installation event missed this repository.
		if ev.Installation.ID != 0 && ev.Repository.FullName != "" {
			if err := h.Store.UpsertRepoInstallation(r.Context(), ev.Repository.FullName, ev.Installation.ID); err != nil {
				h.logError("lazy upsert repo->installation", err)
			}
		}

		job := &store.Job{
			ID:           ev.WorkflowJob.ID,
			Repo:         ev.Repository.FullName,
			JobName:      ev.WorkflowJob.Name,
			RunID:        ev.WorkflowJob.RunID,
			RunAttempt:   ev.WorkflowJob.RunAttempt,
			WorkflowName: ev.WorkflowJob.WorkflowName,
			Action:       "queued",
			Labels:       strings.Join(ev.WorkflowJob.Labels, ","),
			DedupeKey:    strconv.FormatInt(ev.WorkflowJob.ID, 10),
			PayloadJSON:  string(body),
			Status:       "pending",
		}
		inserted, err := h.Store.InsertJobIfNew(r.Context(), job)
		if err != nil {
			h.logError("insert job", err)
			http.Error(w, "store unavailable", http.StatusServiceUnavailable)
			return
		}
		if inserted {
			h.Scheduler.Enqueue(job.ID)
		}
		w.WriteHeader(http.StatusOK)

	case "in_progress":
		// Without a runner binding the job must remain eligible for replay.
		if ev.WorkflowJob.RunnerName == "" {
			if h.Log != nil {
				h.Log.Warn("webhook: in_progress with empty runner_name, skipping", "job_id", ev.WorkflowJob.ID)
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		advanced, err := h.Store.MarkJobInProgress(r.Context(), ev.WorkflowJob.ID, ev.WorkflowJob.RunnerID, ev.WorkflowJob.RunnerName)
		if err != nil {
			h.logError("mark job in_progress", err)
		}
		// A late event must not mark a finished runner busy again.
		if advanced {
			if err := h.Store.UpdateRunnerStatusByName(r.Context(), ev.WorkflowJob.RunnerName, "busy"); err != nil {
				h.logError("update runner status busy", err)
			}
		}
		w.WriteHeader(http.StatusOK)

	case "completed":
		completed, err := h.Store.MarkJobCompleted(r.Context(), ev.WorkflowJob.ID, ev.WorkflowJob.Conclusion)
		if err != nil {
			h.logError("mark job completed", err)
		}
		if completed && ev.WorkflowJob.RunnerName != "" {
			if err := h.Store.UpdateRunnerStatusByName(r.Context(), ev.WorkflowJob.RunnerName, "finished"); err != nil {
				h.logError("update runner status finished", err)
			}
		}
		w.WriteHeader(http.StatusOK)

	default:
		w.WriteHeader(http.StatusOK)
	}
}

func (h *WebhookHandler) publicRepoAllowed(repo scheduler.Repository) bool {
	if !repoIsPublic(repo) {
		return true
	}
	if h.Cfg != nil && h.Cfg.AllowPublicRepos {
		return true
	}
	if h.Cfg == nil || len(h.Cfg.RepoAllowlistSet) == 0 {
		return false
	}
	_, ok := h.Cfg.RepoAllowlistSet[strings.ToLower(strings.TrimSpace(repo.FullName))]
	return ok
}

func repoIsPublic(repo scheduler.Repository) bool {
	switch strings.ToLower(strings.TrimSpace(repo.Visibility)) {
	case "public":
		return true
	case "private", "internal":
		return false
	}
	return !repo.Private
}

// labelsMatch requires every label unless the configured set is empty.
// self-hosted is implicit. Dynamic prefixes admit per-job routing labels.
func labelsMatch(runsOn []string, configured map[string]struct{}, dynamicPrefixes []string) bool {
	if len(configured) == 0 {
		return true
	}
	for _, l := range runsOn {
		k := normalizeLabel(l)
		if k == "self-hosted" {
			continue
		}
		if _, ok := configured[k]; !ok {
			if !hasDynamicLabelPrefix(k, dynamicPrefixes) {
				return false
			}
		}
	}
	return true
}

func hasDynamicLabelPrefix(label string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if prefix != "" && strings.HasPrefix(label, prefix) {
			return true
		}
	}
	return false
}

func normalizeLabel(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func (h *WebhookHandler) logError(msg string, err error) {
	if h.Log != nil {
		h.Log.Error(msg, "error", err)
	}
}

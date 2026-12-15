//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/muhac/actions-runner-pool/internal/store"
)

func buildTestBinary(t *testing.T, binPath string) {
	t.Helper()
	if out, err := exec.Command("go", "build", "-race", "-o", binPath, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
}

// Exercise the signed webhook and dispatch path with a fake GitHub API
// and a no-op runner command.
func TestIntegration_QueuedJob_DispatchesRunner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("RUNNER_COMMAND substitution uses a unix path")
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})

	var instTokenHits, regTokenHits atomic.Int64
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/installations/99/access_tokens":
			instTokenHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "inst-token",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
		case r.URL.Path == "/repos/alice/repo/actions/runners/registration-token":
			regTokenHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "reg-token",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
		case strings.Contains(r.URL.Path, "/actions/jobs/"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     "queued",
				"conclusion": nil,
			})
		case strings.HasSuffix(r.URL.Path, "/actions/runners"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 0,
				"runners":     []any{},
			})
		default:
			t.Errorf("unexpected GitHub call: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		}
	}))
	defer gh.Close()

	tmp := t.TempDir()
	binPath := filepath.Join(tmp, "gharp")
	buildTestBinary(t, binPath)
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(tmp, "it.db")

	st, err := store.OpenSQLite("file:" + dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAppConfig(context.Background(), &store.AppConfig{
		AppID: 1, Slug: "gharp-it", WebhookSecret: itWebhookSecret,
		PEM: pemBytes, ClientID: "Iv1.test", BaseURL: "http://127.0.0.1:" + port,
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	runnerCmd, _ := json.Marshal([]string{
		"/usr/bin/true",
		"{{.ContainerName}}",
		"{{.RegistrationToken}}",
		"{{.RunnerName}}",
		"{{.RepoURL}}",
		"{{.Labels}}",
		"{{.Image}}",
	})

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binPath)
	cmd.Env = append(os.Environ(),
		"PORT="+port,
		"BASE_URL=http://127.0.0.1:"+port,
		"STORE_DSN=file:"+dbPath,
		"GITHUB_API_BASE="+gh.URL,
		"RUNNER_COMMAND="+string(runnerCmd),
		"MAX_CONCURRENT_RUNNERS=4",
		"LOG_LEVEL=warn",
		"RUNNER_NAME_PREFIX=gharp-it-"+t.Name()+"-",
	)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, stderr) }()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	baseURL := "http://127.0.0.1:" + port
	if err := waitForHTTPClient(baseURL+"/healthz", 5*time.Second); err != nil {
		t.Fatalf("healthz never up: %v", err)
	}

	instBody, _ := json.Marshal(map[string]any{
		"action": "created",
		"installation": map[string]any{
			"id":      99,
			"account": map[string]any{"id": 7, "login": "alice", "type": "User"},
		},
		"repositories": []map[string]any{{"full_name": "alice/repo"}},
	})
	resp := postEvent(t, baseURL, "installation", instBody)
	if resp.StatusCode != http.StatusOK {
		buf, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("installation webhook: status=%d body=%s", resp.StatusCode, buf)
	}
	_ = resp.Body.Close()

	jobID := int64(424242)
	jobBody, _ := json.Marshal(map[string]any{
		"action": "queued",
		"workflow_job": map[string]any{
			"id":     jobID,
			"labels": []string{"self-hosted"},
		},
		"repository":   map[string]any{"full_name": "alice/repo", "private": true},
		"installation": map[string]any{"id": 99},
	})
	resp = postEvent(t, baseURL, "workflow_job", jobBody)
	if resp.StatusCode != http.StatusOK {
		buf, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("workflow_job webhook: status=%d body=%s", resp.StatusCode, buf)
	}
	_ = resp.Body.Close()

	// Dispatch runs asynchronously.
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	var (
		containerName string
		runnerName    string
		runnerStatus  string
	)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		err := db.QueryRow(
			`SELECT container_name, runner_name, status FROM runners WHERE repo='alice/repo' LIMIT 1`,
		).Scan(&containerName, &runnerName, &runnerStatus)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if containerName == "" {
		t.Fatalf("no runners row appeared after dispatch (instTokenHits=%d regTokenHits=%d)",
			instTokenHits.Load(), regTokenHits.Load())
	}
	if runnerStatus != "starting" {
		t.Errorf("runners.status=%q, want starting", runnerStatus)
	}
	if containerName != runnerName {
		t.Errorf("container_name=%q runner_name=%q (defaultNameFn returns same)", containerName, runnerName)
	}
	if instTokenHits.Load() < 1 {
		t.Errorf("installation token mints=%d, want at least 1", instTokenHits.Load())
	}
	if regTokenHits.Load() != 1 {
		t.Errorf("registration token mints=%d, want 1", regTokenHits.Load())
	}
}

func TestIntegration_StartupReplay_RecoversPendingJob(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("RUNNER_COMMAND substitution uses a unix path")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	})

	var regHits atomic.Int64
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/installations/77/access_tokens":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "inst-token",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
		case r.URL.Path == "/repos/bob/repo/actions/runners/registration-token":
			regHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "reg-token",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
		case strings.Contains(r.URL.Path, "/actions/jobs/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     "queued",
				"conclusion": nil,
			})
		case strings.HasSuffix(r.URL.Path, "/actions/runners"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 0,
				"runners":     []any{},
			})
		default:
			http.Error(w, "unexpected: "+r.URL.Path, http.StatusInternalServerError)
		}
	}))
	defer gh.Close()

	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "it.db")

	st, err := store.OpenSQLite("file:" + dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := st.SaveAppConfig(ctx, &store.AppConfig{
		AppID: 1, Slug: "gharp-it", WebhookSecret: itWebhookSecret,
		PEM: pemBytes, ClientID: "Iv1.test", BaseURL: "http://127.0.0.1:0",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertInstallation(ctx, &store.Installation{
		ID: 77, AccountID: 8, AccountLogin: "bob", AccountType: "User",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRepoInstallation(ctx, "bob/repo", 77); err != nil {
		t.Fatal(err)
	}
	jobID := int64(555555)
	if _, err := st.InsertJobIfNew(ctx, &store.Job{
		ID: jobID, Repo: "bob/repo", Action: "queued",
		Labels: "self-hosted", DedupeKey: "bob/repo/" + strconv.FormatInt(jobID, 10),
		Status: "pending",
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	binPath := filepath.Join(tmp, "gharp")
	buildTestBinary(t, binPath)
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	runnerCmd, _ := json.Marshal([]string{
		"/usr/bin/true",
		"{{.ContainerName}}", "{{.RegistrationToken}}", "{{.RunnerName}}",
		"{{.RepoURL}}", "{{.Labels}}", "{{.Image}}",
	})

	runCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(runCtx, binPath)
	cmd.Env = append(os.Environ(),
		"PORT="+port,
		"BASE_URL=http://127.0.0.1:"+port,
		"STORE_DSN=file:"+dbPath,
		"GITHUB_API_BASE="+gh.URL,
		"RUNNER_COMMAND="+string(runnerCmd),
		"MAX_CONCURRENT_RUNNERS=4",
		"LOG_LEVEL=warn",
		"RUNNER_NAME_PREFIX=gharp-it-"+t.Name()+"-",
	)
	stderr, _ := cmd.StderrPipe()
	go func() { _, _ = io.Copy(io.Discard, stderr) }()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	if err := waitForHTTPClient("http://127.0.0.1:"+port+"/healthz", 5*time.Second); err != nil {
		t.Fatalf("healthz: %v", err)
	}

	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var status string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		err := db.QueryRow(`SELECT status FROM runners WHERE repo='bob/repo' LIMIT 1`).Scan(&status)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if status != "starting" {
		t.Fatalf("runners row not created by replay (status=%q, regHits=%d)", status, regHits.Load())
	}
	if regHits.Load() != 1 {
		t.Errorf("registration token mints=%d, want 1", regHits.Load())
	}
}

type bootResult struct {
	baseURL string
	dbPath  string
	gh      *httptest.Server
}

func bootFakeGitHub(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func bootBinary(t *testing.T, ghURL string, extraEnv map[string]string) bootResult {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("RUNNER_COMMAND substitution uses a unix path")
	}
	tmp := t.TempDir()
	binPath := filepath.Join(tmp, "gharp")
	buildTestBinary(t, binPath)
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(tmp, "it.db")

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	st, err := store.OpenSQLite("file:" + dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAppConfig(context.Background(), &store.AppConfig{
		AppID: 1, Slug: "gharp-it", WebhookSecret: itWebhookSecret,
		PEM: pemBytes, ClientID: "Iv1.test", BaseURL: "http://127.0.0.1:" + port,
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	defaultRunnerCmd, _ := json.Marshal([]string{
		"/usr/bin/true",
		"{{.ContainerName}}", "{{.RegistrationToken}}", "{{.RunnerName}}",
		"{{.RepoURL}}", "{{.Labels}}", "{{.Image}}",
	})

	env := map[string]string{
		"PORT":                   port,
		"BASE_URL":               "http://127.0.0.1:" + port,
		"STORE_DSN":              "file:" + dbPath,
		"GITHUB_API_BASE":        ghURL,
		"RUNNER_COMMAND":         string(defaultRunnerCmd),
		"MAX_CONCURRENT_RUNNERS": "4",
		"LOG_LEVEL":              "warn",
		// Keep cleanup isolated from other runners on a shared Docker host.
		"RUNNER_NAME_PREFIX": "gharp-it-" + t.Name() + "-",
	}
	for k, v := range extraEnv {
		env[k] = v
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binPath)
	envSlice := os.Environ()
	for k, v := range env {
		envSlice = append(envSlice, k+"="+v)
	}
	cmd.Env = envSlice
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, stderr) }()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	baseURL := "http://127.0.0.1:" + port
	if err := waitForHTTPClient(baseURL+"/healthz", 5*time.Second); err != nil {
		t.Fatalf("healthz: %v", err)
	}
	return bootResult{baseURL: baseURL, dbPath: dbPath}
}

func installRepo(t *testing.T, baseURL string, instID int64, repo string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"action": "created",
		"installation": map[string]any{
			"id":      instID,
			"account": map[string]any{"id": 1, "login": "owner", "type": "User"},
		},
		"repositories": []map[string]any{{"full_name": repo}},
	})
	resp := postEvent(t, baseURL, "installation", body)
	if resp.StatusCode != http.StatusOK {
		buf, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("installation webhook: status=%d body=%s", resp.StatusCode, buf)
	}
	_ = resp.Body.Close()
}

func queueJob(t *testing.T, baseURL string, jobID, instID int64, repo string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"action": "queued",
		"workflow_job": map[string]any{
			"id":     jobID,
			"labels": []string{"self-hosted"},
		},
		"repository":   map[string]any{"full_name": repo, "private": true},
		"installation": map[string]any{"id": instID},
	})
	resp := postEvent(t, baseURL, "workflow_job", body)
	if resp.StatusCode != http.StatusOK {
		buf, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("workflow_job webhook: status=%d body=%s", resp.StatusCode, buf)
	}
	_ = resp.Body.Close()
}

func happyGitHubHandler(instHits, regHits *atomic.Int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			if instHits != nil {
				instHits.Add(1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "inst-token",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
		case strings.HasSuffix(r.URL.Path, "/actions/runners/registration-token"):
			if regHits != nil {
				regHits.Add(1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "reg-token",
				"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
		case strings.Contains(r.URL.Path, "/actions/jobs/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     "queued",
				"conclusion": nil,
			})
		case strings.HasSuffix(r.URL.Path, "/actions/runners"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 0,
				"runners":     []any{},
			})
		default:
			http.Error(w, "unexpected: "+r.URL.Path, http.StatusInternalServerError)
		}
	}
}

// pollRunnerCount waits for `runners` to grow to atLeast rows, returning the
// final count. Fails the test on timeout.
func pollRunnerCount(t *testing.T, dbPath string, atLeast int, timeout time.Duration) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	deadline := time.Now().Add(timeout)
	var n int
	for time.Now().Before(deadline) {
		_ = db.QueryRow(`SELECT count(*) FROM runners`).Scan(&n)
		if n >= atLeast {
			return n
		}
		time.Sleep(20 * time.Millisecond)
	}
	return n
}

func waitForFile(path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("timed out after %s waiting for %s", timeout, path)
}

func TestIntegration_SIGTERM_DrainsInflightDispatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("RUNNER_COMMAND substitution uses a unix path")
	}

	var instHits, regHits atomic.Int64
	gh := bootFakeGitHub(t, happyGitHubHandler(&instHits, &regHits))

	tmp := t.TempDir()
	binPath := filepath.Join(tmp, "gharp")
	buildTestBinary(t, binPath)
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(tmp, "it.db")
	startedPath := filepath.Join(tmp, "launch-started")
	finishedPath := filepath.Join(tmp, "launch-finished")

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	st, err := store.OpenSQLite("file:" + dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAppConfig(context.Background(), &store.AppConfig{
		AppID: 1, Slug: "gharp-it", WebhookSecret: itWebhookSecret,
		PEM: pemBytes, ClientID: "Iv1.test", BaseURL: "http://127.0.0.1:" + port,
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	runnerCmd, _ := json.Marshal([]string{
		"/bin/sh",
		"-c",
		"echo started > \"" + startedPath + "\" && sleep 1 && echo finished > \"" + finishedPath + "\"",
		"sh",
		"{{.ContainerName}}", "{{.RegistrationToken}}", "{{.RunnerName}}",
		"{{.RepoURL}}", "{{.Labels}}", "{{.Image}}",
	})

	cmd := exec.Command(binPath)
	cmd.Env = append(os.Environ(),
		"PORT="+port,
		"BASE_URL=http://127.0.0.1:"+port,
		"STORE_DSN=file:"+dbPath,
		"GITHUB_API_BASE="+gh.URL,
		"RUNNER_COMMAND="+string(runnerCmd),
		"MAX_CONCURRENT_RUNNERS=4",
		"LOG_LEVEL=warn",
		"RUNNER_NAME_PREFIX=gharp-it-"+t.Name()+"-",
	)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, stderr) }()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	waited := false
	t.Cleanup(func() {
		if waited {
			return
		}
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})

	baseURL := "http://127.0.0.1:" + port
	if err := waitForHTTPClient(baseURL+"/healthz", 5*time.Second); err != nil {
		t.Fatalf("healthz never up: %v", err)
	}

	installRepo(t, baseURL, 99, "owner/repo")
	queueJob(t, baseURL, 7777, 99, "owner/repo")

	if err := waitForFile(startedPath, 5*time.Second); err != nil {
		t.Fatalf("launch never started: %v", err)
	}

	waitDone := make(chan error, 1)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal: %v", err)
	}
	go func() { waitDone <- cmd.Wait() }()

	select {
	case err := <-waitDone:
		waited = true
		t.Fatalf("process exited before inflight dispatch drained: %v", err)
	case <-time.After(200 * time.Millisecond):
		// The runner script sleeps for 1s, so the process must still be alive
		// at 200ms — well within the drain window.
	}

	if err := waitForFile(finishedPath, 5*time.Second); err != nil {
		t.Fatalf("launch did not finish during drain window: %v", err)
	}

	select {
	case err := <-waitDone:
		waited = true
		if err != nil {
			t.Fatalf("wait after drain: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("process did not exit after drained launch completed")
	}

	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	var runnerStatus, jobStatus string
	if err := db.QueryRow(`SELECT status FROM runners WHERE repo='owner/repo' LIMIT 1`).Scan(&runnerStatus); err != nil {
		t.Fatalf("runners row missing after drain: %v", err)
	}
	if err := db.QueryRow(`SELECT status FROM jobs WHERE id=7777`).Scan(&jobStatus); err != nil {
		t.Fatalf("job row missing after drain: %v", err)
	}
	if runnerStatus != "starting" {
		t.Fatalf("runners.status=%q, want starting after drained launch", runnerStatus)
	}
	if jobStatus != "dispatched" {
		t.Fatalf("jobs.status=%q, want dispatched after drained launch", jobStatus)
	}
	if regHits.Load() != 1 {
		t.Fatalf("registration token mints=%d, want 1", regHits.Load())
	}
}

func TestIntegration_ConcurrencyCap_BlocksLaunch(t *testing.T) {
	var instHits, regHits atomic.Int64
	gh := bootFakeGitHub(t, happyGitHubHandler(&instHits, &regHits))

	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "it.db")
	// Use a real container to keep the slot occupied. Reconciliation
	// would release a missing container's slot at startup.
	containerName := "gharp-it-cap-occupied"
	if out, err := exec.Command("docker", "run", "-d", "--rm",
		"--name", containerName, "busybox", "sleep", "60").CombinedOutput(); err != nil {
		t.Skipf("skipping: docker unavailable for cap test seed: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", containerName).Run()
	})
	st, err := store.OpenSQLite("file:" + dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InsertRunner(context.Background(), &store.Runner{
		ContainerName: containerName, Repo: "owner/repo",
		RunnerName: containerName, Labels: "self-hosted", Status: "starting",
		StartedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	binPath := filepath.Join(tmp, "gharp")
	buildTestBinary(t, binPath)
	port, _ := freePort()

	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	st2, _ := store.OpenSQLite("file:" + dbPath)
	if err := st2.SaveAppConfig(context.Background(), &store.AppConfig{
		AppID: 1, Slug: "gharp-it", WebhookSecret: itWebhookSecret,
		PEM: pemBytes, ClientID: "Iv1.test", BaseURL: "http://127.0.0.1:" + port,
	}); err != nil {
		t.Fatal(err)
	}
	_ = st2.Close()

	runnerCmd, _ := json.Marshal([]string{
		"/usr/bin/true",
		"{{.ContainerName}}", "{{.RegistrationToken}}", "{{.RunnerName}}",
		"{{.RepoURL}}", "{{.Labels}}", "{{.Image}}",
	})
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binPath)
	cmd.Env = append(os.Environ(),
		"PORT="+port, "BASE_URL=http://127.0.0.1:"+port,
		"STORE_DSN=file:"+dbPath, "GITHUB_API_BASE="+gh.URL,
		"RUNNER_COMMAND="+string(runnerCmd),
		"MAX_CONCURRENT_RUNNERS=1", "LOG_LEVEL=warn",
		"RUNNER_NAME_PREFIX=gharp-it-cap-",
	)
	stderr, _ := cmd.StderrPipe()
	go func() { _, _ = io.Copy(io.Discard, stderr) }()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })

	baseURL := "http://127.0.0.1:" + port
	if err := waitForHTTPClient(baseURL+"/healthz", 5*time.Second); err != nil {
		t.Fatal(err)
	}

	installRepo(t, baseURL, 99, "owner/repo")
	queueJob(t, baseURL, 1234, 99, "owner/repo")

	// Observe the initial dispatch before the two-second capacity retry.
	time.Sleep(300 * time.Millisecond)

	db, _ := sql.Open("sqlite", "file:"+dbPath)
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM runners`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("runners count=%d, want 1 (cap should block launch)", n)
	}
	// Reconciliation may request an installation token at startup.
	// Only dispatch requests a registration token.
	if regHits.Load() != 0 {
		t.Errorf("registration token mints=%d, want 0 under cap (dispatch must not run)", regHits.Load())
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM jobs WHERE id=1234`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "pending" {
		t.Errorf("jobs.status=%q, want pending", status)
	}
}

// Use a missing executable to fail at Start, before the launch observation window.
func TestIntegration_LaunchExecMissing_RunnerMarkedFinished(t *testing.T) {
	var instHits, regHits atomic.Int64
	gh := bootFakeGitHub(t, happyGitHubHandler(&instHits, &regHits))

	missingPath := "/nonexistent/binary-that-does-not-exist-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	runnerCmd, _ := json.Marshal([]string{
		missingPath,
		"{{.ContainerName}}", "{{.RegistrationToken}}", "{{.RunnerName}}",
		"{{.RepoURL}}", "{{.Labels}}", "{{.Image}}",
	})
	r := bootBinary(t, gh.URL, map[string]string{
		"RUNNER_COMMAND": string(runnerCmd),
	})

	installRepo(t, r.baseURL, 99, "owner/repo")
	queueJob(t, r.baseURL, 4321, 99, "owner/repo")

	db, _ := sql.Open("sqlite", "file:"+r.dbPath)
	defer func() { _ = db.Close() }()
	var status string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		err := db.QueryRow(`SELECT status FROM runners WHERE repo='owner/repo' LIMIT 1`).Scan(&status)
		if err == nil && status == "finished" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if status != "finished" {
		t.Fatalf("runners.status=%q, want finished after launch exec error", status)
	}
}

// A queued event alone cannot create the installation record needed by dispatch.
func TestIntegration_LazyInstallationRecovers_AfterFollowupEvent(t *testing.T) {
	var instHits, regHits atomic.Int64
	gh := bootFakeGitHub(t, happyGitHubHandler(&instHits, &regHits))
	r := bootBinary(t, gh.URL, nil)

	queueJob(t, r.baseURL, 9999, 88, "owner/repo")

	time.Sleep(200 * time.Millisecond)
	if regHits.Load() != 0 {
		t.Fatalf("registration token minted before installation event: %d", regHits.Load())
	}
	if got := pollRunnerCount(t, r.dbPath, 1, 200*time.Millisecond); got != 0 {
		t.Fatalf("runners count=%d before install, want 0", got)
	}

	installRepo(t, r.baseURL, 88, "owner/repo")

	// The installation event restores the mapping. Dispatch waits for replay.
	db, _ := sql.Open("sqlite", "file:"+r.dbPath)
	defer func() { _ = db.Close() }()
	var instID int64
	if err := db.QueryRow(`SELECT installation_id FROM installation_repos WHERE repo='owner/repo'`).Scan(&instID); err != nil {
		t.Fatalf("installation_repos row missing after installation event: %v", err)
	}
	if instID != 88 {
		t.Errorf("installation_repos.installation_id=%d, want 88", instID)
	}
}

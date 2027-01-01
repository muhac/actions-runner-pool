package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// GenerateJITConfig registers a repository runner and returns its single-use
// encoded configuration. The response and transport diagnostics are sensitive.
func (c *Client) GenerateJITConfig(ctx context.Context, installationToken, owner, repo, name string, runnerGroupID int64, labels []string, workFolder string) (string, error) {
	if owner == "" || repo == "" || strings.ContainsAny(owner+repo, "/\\") ||
		owner == "." || owner == ".." || repo == "." || repo == ".." {
		return "", errors.New("generate JIT config: invalid repository")
	}
	if runnerGroupID < 1 {
		return "", errors.New("generate JIT config: invalid runner group ID")
	}
	payload, err := json.Marshal(struct {
		Name          string   `json:"name"`
		RunnerGroupID int64    `json:"runner_group_id"`
		Labels        []string `json:"labels"`
		WorkFolder    string   `json:"work_folder"`
	}{Name: name, RunnerGroupID: runnerGroupID, Labels: labels, WorkFolder: workFolder})
	if err != nil {
		return "", errors.New("generate JIT config: cannot encode request")
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/actions/runners/generate-jitconfig",
		c.cfg.GitHubAPIBase, url.PathEscape(owner), url.PathEscape(repo))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", errors.New("generate JIT config: cannot create request")
	}
	req.Header.Set("Authorization", "Bearer "+installationToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")

	client := *c.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		var timeout net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
			// Preserve context.DeadlineExceeded without exposing transport details.
			return "", fmt.Errorf("generate JIT config: request failed: %w", context.DeadlineExceeded)
		}
		return "", errors.New("generate JIT config: request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("generate JIT config: status %d", resp.StatusCode)
	}

	const maxResponseBytes = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(raw) > maxResponseBytes {
		return "", errors.New("generate JIT config: cannot read response")
	}
	var body struct {
		EncodedJITConfig string `json:"encoded_jit_config"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", errors.New("generate JIT config: invalid response")
	}
	if body.EncodedJITConfig == "" || strings.ContainsAny(body.EncodedJITConfig, " \t\r\n\x00") {
		return "", errors.New("generate JIT config: missing or invalid encoded config")
	}
	return body.EncodedJITConfig, nil
}

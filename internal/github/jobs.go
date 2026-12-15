package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// WorkflowJobStatus represents the current status of a workflow job from GitHub's API.
type WorkflowJobStatus struct {
	Status     string
	Conclusion string
	// NotFound covers deleted and inaccessible jobs (404).
	NotFound bool
	// AuthFailed indicates a 401 or 403 after checking for rate limits.
	AuthFailed bool
}

// WorkflowJob reports missing jobs and authorization failures separately
// so dispatch and reconciliation can apply their own cancellation rules.
func (c *Client) WorkflowJob(ctx context.Context, installationToken, repoFullName string, jobID int64) (*WorkflowJobStatus, error) {
	owner, repo, err := splitRepoFullName(repoFullName)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/actions/jobs/%d",
		c.cfg.GitHubAPIBase, url.PathEscape(owner), url.PathEscape(repo), jobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+installationToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return &WorkflowJobStatus{NotFound: true}, nil
	}
	// Must be checked before the 403→AuthFailed mapping: GitHub's
	// primary and secondary rate limits also answer 403.
	if isRateLimited(resp) {
		return nil, fmt.Errorf("workflow job: rate limited (status %d, retry-after %q)",
			resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return &WorkflowJobStatus{AuthFailed: true}, nil
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("workflow job: status %d", resp.StatusCode)
	}
	var body struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode workflow job: %w", err)
	}
	if body.Status == "" {
		return nil, errors.New("workflow job: empty status in response")
	}
	return &WorkflowJobStatus{Status: body.Status, Conclusion: body.Conclusion}, nil
}

func isRateLimited(resp *http.Response) bool {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return false
	}
	if resp.Header.Get("Retry-After") != "" {
		return true
	}
	return resp.Header.Get("X-RateLimit-Remaining") == "0"
}

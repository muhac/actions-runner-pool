package reconciler

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ExecDocker implements Docker by shelling out to the docker CLI.
type ExecDocker struct{}

func NewExecDocker() *ExecDocker { return &ExecDocker{} }

// Inspect reports whether the named container exists in any state.
func (ExecDocker) Inspect(ctx context.Context, containerName string) (bool, error) {
	cmd := exec.CommandContext(ctx, "docker", "inspect", "--type=container", "--format={{.Id}}", containerName)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// Exit code 1 also covers daemon and permission errors.
		out := stderr.String()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 &&
			(strings.Contains(out, "No such object") || strings.Contains(out, "No such container")) {
			return false, nil
		}
		return false, fmt.Errorf("docker inspect %q: %w (stderr=%q)", containerName, err, out)
	}
	return true, nil
}

// ListByPrefix checks the exact prefix because Docker's name filter
// also matches substrings.
func (ExecDocker) ListByPrefix(ctx context.Context, prefix string) ([]ContainerInfo, error) {
	cmd := exec.CommandContext(ctx, "docker", "ps", "-a", "--filter", "name="+prefix, "--format", "{{.Names}}|{{.CreatedAt}}")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("docker ps: %w (stderr=%q)", err, stderr.String())
	}
	var out []ContainerInfo
	sc := bufio.NewScanner(&stdout)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		name, createdRaw, _ := strings.Cut(line, "|")
		name = strings.TrimSpace(name)
		if name == "" || !strings.HasPrefix(name, prefix) {
			continue
		}
		info := ContainerInfo{Name: name}
		if t, err := parseDockerCreatedAt(strings.TrimSpace(createdRaw)); err == nil {
			info.CreatedAt = t
		}
		out = append(out, info)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan docker ps output: %w", err)
	}
	return out, nil
}

// Docker timestamps may include fractional seconds or omit the zone name.
func parseDockerCreatedAt(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("empty createdAt")
	}
	layouts := []string{
		"2006-01-02 15:04:05 -0700 MST",
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05 -0700",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized createdAt format: %q", s)
}

// ForceRemove tolerates containers that exited and disappeared after listing.
func (ExecDocker) ForceRemove(ctx context.Context, containerName string) error {
	cmd := exec.CommandContext(ctx, "docker", "rm", "-f", containerName)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		out := stderr.String()
		if strings.Contains(out, "No such container") {
			return nil
		}
		return fmt.Errorf("docker rm -f %q: %w (stderr=%q)", containerName, err, out)
	}
	return nil
}

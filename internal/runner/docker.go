// Package runner renders and executes the configured runner command.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"text/template"
	"time"

	"github.com/muhac/actions-runner-pool/internal/config"
)

type Launcher struct {
	cfg                 *config.Config
	launchObserveWindow time.Duration
}

func NewLauncher(cfg *config.Config) *Launcher {
	return &Launcher{
		cfg:                 cfg,
		launchObserveWindow: 2 * time.Second,
	}
}

// Spec supplies the template values for a single launch.
type Spec struct {
	ContainerName     string
	RegistrationToken string
	JITConfig         string
	RunnerName        string
	RepoURL           string
	Labels            string
	Image             string
}

// Launch checks for early command failures. A successful return does
// not establish that the runner registered or claimed a job.
func (l *Launcher) Launch(ctx context.Context, spec Spec) error {
	if spec.Image == "" {
		spec.Image = l.cfg.RunnerImage
	}
	jit := l.cfg.RunnerUsesJITConfig
	if jit && spec.JITConfig == "" {
		return errors.New("runner command requires JIT config")
	}
	args := make([]string, len(l.cfg.RunnerCommand))
	hasJITConfig := false
	for i, raw := range l.cfg.RunnerCommand {
		rendered, err := renderArg(raw, spec)
		if err != nil {
			if jit {
				return fmt.Errorf("cannot render JIT runner command argument %d", i)
			}
			return fmt.Errorf("render arg %d (%q): %w", i, raw, err)
		}
		args[i] = rendered
		if jit && strings.Contains(rendered, spec.JITConfig) {
			if i == 0 {
				return errors.New("JIT config cannot be used as the executable")
			}
			hasJITConfig = true
		}
	}
	if jit && !hasJITConfig {
		return errors.New("runner command did not render the JIT config")
	}
	// Leave stdout and stderr unattached so child output cannot expose credentials.
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	if err := cmd.Start(); err != nil {
		if jit {
			return errors.New("cannot start JIT runner command")
		}
		return err
	}
	return l.observeLaunch(ctx, cmd)
}

func (l *Launcher) observeLaunch(ctx context.Context, cmd *exec.Cmd) error {
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	window := l.launchObserveWindow
	if window <= 0 {
		window = 2 * time.Second
	}
	timer := time.NewTimer(window)
	defer timer.Stop()

	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("runner command exited during launch: %w", err)
		}
		return nil
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func renderArg(raw string, spec Spec) (string, error) {
	t, err := template.New("arg").Parse(raw)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, spec); err != nil {
		return "", err
	}
	return buf.String(), nil
}

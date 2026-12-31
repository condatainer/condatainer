// Package command runs the commands of a scheduler: the time limit, the environment and what a failure says.
package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// Sibling resolves a companion binary name relative to an already-known absolute binary path.
//   - When base is absolute, it checks the same directory (two fast os.Stat calls instead of a full PATH scan).
//   - Falls back to exec.LookPath when base is relative or not absolute.
func Sibling(base, name string) string {
	if filepath.IsAbs(base) {
		p := filepath.Join(filepath.Dir(base), name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
		return ""
	}
	p, _ := exec.LookPath(name)
	return p
}

// Timeout is the maximum time to wait for a scheduler command to respond.
// It is set once the config is loaded, before a scheduler is asked anything.
// A value of 0 disables the timeout (command runs until completion).
var Timeout = 0 * time.Second

// Env is the environment of a scheduler command: the process's, with the user's own HOME restored when home_override replaced it. nil means inherit.
func Env() []string {
	real := os.Getenv(utils.EnvRealHome)
	if real == "" {
		return nil
	}
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "HOME=") {
			env = append(env, entry)
		}
	}
	return append(env, "HOME="+real)
}

// EnvWithout is Env without the named variables.
func EnvWithout(names ...string) []string {
	env := Env()
	if env == nil {
		env = os.Environ()
	}
	return slices.DeleteFunc(env, func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(names, name)
	})
}

// WithOutput is err followed by what the command printed, since that is where the scheduler says why it failed.
func WithOutput(err error, out []byte) error {
	text := strings.TrimSpace(string(out))
	if text == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, text)
}

// outputWaitDelay is how long a stopped or ended command's children may hold its output open.
const outputWaitDelay = 2 * time.Second

// Run executes a scheduler CLI command with Timeout.
//   - Returns TimeoutError if the command does not respond within the timeout.
//   - Returns the error of ctx if the caller's own deadline or cancel stopped it.
//   - If Timeout is 0, the command runs without a time limit.
//   - It runs with the user's own HOME, not home_override.
func Run(ctx context.Context, schedulerName, operation, bin string, args ...string) ([]byte, error) {
	return RunEnv(ctx, Env(), schedulerName, operation, bin, args...)
}

// RunEnv is Run with the given environment. A nil env inherits the process's.
func RunEnv(ctx context.Context, env []string, schedulerName, operation, bin string, args ...string) ([]byte, error) {
	var out bytes.Buffer
	err := run(ctx, env, &out, &out, schedulerName, operation, bin, args)
	return out.Bytes(), err
}

// RunSplit is RunEnv with what the command printed on stdout and on stderr apart.
// A document on stdout needs it, since a line of stderr can land in the middle of the document.
func RunSplit(ctx context.Context, env []string, schedulerName, operation, bin string, args ...string) (stdout, stderr []byte, err error) {
	var out, errOut bytes.Buffer
	err = run(ctx, env, &out, &errOut, schedulerName, operation, bin, args)
	return out.Bytes(), errOut.Bytes(), err
}

// Exited reports whether err is a command that ran and exited with a failure, which is not a timeout or a tool that did not start.
func Exited(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit)
}

// run runs the command and fills stdout and stderr, which are empty when it was stopped.
func run(ctx context.Context, env []string, stdout, stderr *bytes.Buffer, schedulerName, operation, bin string, args []string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx := ctx
	if Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Env = env
	cmd.WaitDelay = outputWaitDelay
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		err = fmt.Errorf("%s: %q stopped: %w", schedulerName, operation, ctx.Err())
	case runCtx.Err() != nil:
		err = &model.TimeoutError{Scheduler: schedulerName, Operation: operation, Timeout: Timeout}
	case errors.Is(err, exec.ErrWaitDelay):
		// The command succeeded, and only a child it left behind held the output open.
		return nil
	default:
		return err
	}
	stdout.Reset()
	stderr.Reset()
	return err
}

// Package conda manages the Conda environment mounted at /cnt_env from inside
// the container, and reads and exports that environment from the host.
package conda

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/toolpath"
)

var (
	// ErrNotInContainer reports a command for the mounted environment that was typed on the host.
	ErrNotInContainer = errors.New("this command works inside a container, on its environment overlay")
	// ErrNoEnvironment reports a container started without an environment overlay.
	ErrNoEnvironment = errors.New("this container has no environment overlay")
	// ErrNotWritable reports a change to an environment that is mounted read-only.
	ErrNotWritable = errors.New("the environment is not writable")
	// ErrEmpty reports an environment that no package was installed in.
	ErrEmpty = errors.New("the environment is empty")
	// ErrIncomplete reports an environment without its package history, which an interrupted first install leaves.
	ErrIncomplete = errors.New("the environment is incomplete")
)

// emptyError is ErrEmpty, with the command that fills the environment when it is writable.
func emptyError(writable bool) error {
	if writable {
		return fmt.Errorf("%w; install a package with: condatainer env install <package>", ErrEmpty)
	}
	return ErrEmpty
}

// Environment is the mounted conda prefix managed by an in-container command.
type Environment struct {
	Root            string
	CondarcPath     string
	PinnedPath      string
	Micromamba      string
	DefaultChannels []string
	Writable        bool
}

// ResolveEnvironment validates the in-container runtime contract.
//   - Read-only commands need a mounted prefix; mutating commands also require the separate writable marker.
//   - CNT_CONDA_ROOT is the authoritative project path.
func ResolveEnvironment(requireWritable bool) (*Environment, error) {
	return resolveEnvironment(requireWritable, false)
}

// ResolveInstallEnvironment allows install to create the project root in a
// writable blank image. No other command may initialize the environment as
// a side effect.
func ResolveInstallEnvironment() (*Environment, error) {
	return resolveEnvironment(true, true)
}

func resolveEnvironment(requireWritable, allowInitialize bool) (*Environment, error) {
	if os.Getenv("IN_CONDATAINER") == "" {
		return nil, ErrNotInContainer
	}

	root := filepath.Clean(os.Getenv("CNT_CONDA_ROOT"))
	if root == "." || root == "" {
		return nil, ErrNoEnvironment
	}
	writable := os.Getenv("CNT_CONDA_WRITABLE") == "1"
	if requireWritable && !writable {
		return nil, ErrNotWritable
	}

	info, err := os.Stat(root)
	if os.IsNotExist(err) && allowInitialize {
		if err := os.MkdirAll(root, 0o755); err != nil {
			return nil, fmt.Errorf("cannot create %s: %w", root, err)
		}
		info, err = os.Stat(root)
	}
	if os.IsNotExist(err) {
		return nil, emptyError(writable)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot access environment at %s: %w", root, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("the environment is not a directory: %s", root)
	}

	mmPath, err := toolpath.Resolve("micromamba")
	if err != nil {
		return nil, err
	}

	env := &Environment{
		Root:            root,
		CondarcPath:     filepath.Join(root, ".condarc"),
		PinnedPath:      filepath.Join(root, "conda-meta", "pinned"),
		Micromamba:      mmPath,
		DefaultChannels: splitRuntimeChannels(os.Getenv("CNT_CONDA_CHANNELS")),
		Writable:        writable,
	}
	if !allowInitialize {
		state, err := env.State()
		if err != nil {
			return nil, fmt.Errorf("cannot read the environment at %s: %w", root, err)
		}
		switch state {
		case PrefixFresh:
			return nil, emptyError(writable)
		case PrefixPartial:
			return nil, fmt.Errorf("%w: %s has no conda-meta/history", ErrIncomplete, root)
		}
	}
	return env, nil
}

func splitRuntimeChannels(value string) []string {
	var channels []string
	for _, channel := range strings.Split(value, "|") {
		if channel = strings.TrimSpace(channel); channel != "" {
			channels = append(channels, channel)
		}
	}
	return deduplicate(channels)
}

// PrefixState reports whether a prefix is fresh, initialized, or partial.
type PrefixState int

const (
	PrefixFresh PrefixState = iota
	PrefixInitialized
	PrefixPartial
)

func (e *Environment) State() (PrefixState, error) {
	meta := filepath.Join(e.Root, "conda-meta")
	info, err := os.Stat(meta)
	if os.IsNotExist(err) {
		return PrefixFresh, nil
	}
	if err != nil {
		return PrefixPartial, err
	}
	if !info.IsDir() {
		return PrefixPartial, nil
	}
	if _, err := os.Stat(filepath.Join(meta, "history")); err == nil {
		return PrefixInitialized, nil
	} else if !os.IsNotExist(err) {
		return PrefixPartial, err
	}
	return PrefixPartial, nil
}

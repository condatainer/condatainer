package conda

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/procgroup"
	"go.yaml.in/yaml/v3"
)

// rollbackGrace is how long a stopped Micromamba has to take back what it changed.
const rollbackGrace = 20 * time.Second

type IO struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

func (e *Environment) commandEnv() []string {
	managed := map[string]bool{
		"CONDA_PREFIX": true, "CONDARC": true, "MAMBARC": true, "MAMBA_NO_RC": true,
		"MAMBA_ROOT_PREFIX": true, "MAMBA_TARGET_PREFIX": true,
	}
	env := make([]string, 0, len(os.Environ())+4)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !managed[name] {
			env = append(env, entry)
		}
	}
	env = append(env,
		"CONDA_PREFIX="+e.Root,
		"MAMBA_ROOT_PREFIX="+e.Root,
	)
	return env
}

// command returns the micromamba process for command, whose first word is the operation.
//   - install and update also read a file, whose name: would select another environment, so they are given this one as an option.
func (e *Environment) command(ctx context.Context, command ...string) *exec.Cmd {
	configArgs := []string{"--rc-file", e.CondarcPath}
	if _, err := os.Stat(e.CondarcPath); os.IsNotExist(err) {
		configArgs = []string{"--no-rc"}
	}
	if len(command) > 0 && (command[0] == "install" || command[0] == "update") {
		command = slices.Insert(slices.Clone(command), 1, "--prefix", e.Root)
	}
	commandArgs := append(configArgs, command...)
	cmd := exec.CommandContext(ctx, e.Micromamba, commandArgs...)
	cmd.Env = e.commandEnv()
	// Only an interrupt makes Micromamba roll back. It dies at once on SIGTERM.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = rollbackGrace
	// Outside this process's group, a SIGTERM to the group cannot cut the rollback off. At a terminal it stays, for a typed interrupt.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: !procgroup.HasTerminal()}
	return cmd
}

// Run runs a Micromamba command on the environment.
//   - When ctx ends, Micromamba is interrupted and rolls back, and the error is that of ctx. Micromamba itself exits with 0 then.
func (e *Environment) Run(ctx context.Context, streams IO, command ...string) error {
	cmd := e.command(ctx, command...)
	cmd.Stdin = streams.Stdin
	cmd.Stdout = streams.Stdout
	cmd.Stderr = streams.Stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Install lets Micromamba initialize a missing root or modify an existing one, then installs the pip packages of an explicit spec.
//   - The channels of the first install are saved for later ones, unless it is a dry run.
func (e *Environment) Install(ctx context.Context, args []string, streams IO) error {
	dir, err := os.MkdirTemp("", "conda-packages-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) //nolint:errcheck
	condaArgs, err := micromambaArgs(args, dir)
	if err != nil {
		return err
	}
	if err := e.installConda(ctx, condaArgs, streams); err != nil {
		return err
	}
	return e.installPip(ctx, args, streams)
}

func (e *Environment) installConda(ctx context.Context, args []string, streams IO) error {
	if _, err := os.Stat(e.CondarcPath); err == nil {
		command := append([]string{"install"}, args...)
		return e.Run(ctx, streams, command...)
	} else if !os.IsNotExist(err) {
		return err
	}

	channels := projectChannels(args, e.DefaultChannels)
	command := []string{"install"}
	for _, channel := range channels {
		command = append(command, "-c", channel)
	}
	command = append(command, args...)
	if err := e.Run(ctx, streams, command...); err != nil {
		return err
	}
	if slices.Contains(args, "--dry-run") {
		return nil
	}
	return WriteChannels(e.CondarcPath, channels)
}

// installPip installs the pip packages that the explicit specs among args list.
//   - Nothing is installed when a Conda package of the list is missing: Micromamba exits with 0 after a "no" at its question, and after a dry run.
func (e *Environment) installPip(ctx context.Context, args []string, streams IO) error {
	_, files := readInstallArgs(args)
	var requirements []string
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue // a link, which only Micromamba reads
		}
		spec, _ := scanExplicit(data)
		if len(spec.pip) > 0 && !e.has(spec.conda) {
			return nil
		}
		requirements = append(requirements, spec.pip...)
	}
	if len(requirements) == 0 || slices.Contains(args, "--dry-run") || slices.Contains(args, "--download-only") {
		return nil
	}

	list, err := os.CreateTemp("", "pip-packages-*.txt")
	if err != nil {
		return err
	}
	defer os.Remove(list.Name()) //nolint:errcheck
	_, err = list.WriteString(strings.Join(requirements, "\n") + "\n")
	if err := errors.Join(err, list.Close()); err != nil {
		return err
	}
	return e.Run(ctx, streams, PipCommand(e.Root, list.Name())...)
}

// has reports whether the environment has the package of every link.
func (e *Environment) has(links []string) bool {
	for _, link := range links {
		name := strings.TrimSuffix(strings.TrimSuffix(path.Base(link), ".conda"), ".tar.bz2")
		if _, err := os.Stat(filepath.Join(e.Root, "conda-meta", name+".json")); err != nil {
			return false
		}
	}
	return true
}

// PipCommand is the Micromamba command that installs exactly the requirements in the file list into prefix.
//   - It runs in the activated environment, as the pip of a YAML file does, so a package is compiled with the same tools.
func PipCommand(prefix, list string) []string {
	return []string{"run", "-p", prefix, "python", "-m", "pip", "install", "--no-deps", "--no-input", "-r", list}
}

// micromambaArgs returns args with each of CondaTainer's lists replaced by a Conda list in dir, which Micromamba can read.
func micromambaArgs(args []string, dir string) ([]string, error) {
	args = slices.Clone(args)
	_, files := readInstallArgs(args)
	for n, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue // a link, which only Micromamba reads
		}
		list, ok := ForMicromamba(data)
		if !ok {
			continue
		}
		target := filepath.Join(dir, fmt.Sprintf("%d.txt", n))
		if err := os.WriteFile(target, list, 0o600); err != nil {
			return nil, err
		}
		for i, arg := range args {
			switch {
			case arg == file && i > 0 && (args[i-1] == "-f" || args[i-1] == "--file"):
				args[i] = target
			case arg == "--file="+file, arg == "-f="+file, arg == "-f"+file:
				args[i] = "--file=" + target
			}
		}
	}
	return args, nil
}

// readInstallArgs returns the channels and the files that the arguments of an install name.
func readInstallArgs(args []string) (channels, files []string) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-c" || args[i] == "--channel":
			if i+1 < len(args) {
				i++
				channels = append(channels, args[i])
			}
		case strings.HasPrefix(args[i], "--channel="):
			channels = append(channels, strings.TrimPrefix(args[i], "--channel="))
		case strings.HasPrefix(args[i], "-c="):
			channels = append(channels, strings.TrimPrefix(args[i], "-c="))
		case strings.HasPrefix(args[i], "-c"):
			channels = append(channels, strings.TrimPrefix(args[i], "-c"))
		case args[i] == "-f" || args[i] == "--file":
			if i+1 < len(args) {
				i++
				files = append(files, args[i])
			}
		case strings.HasPrefix(args[i], "--file="):
			files = append(files, strings.TrimPrefix(args[i], "--file="))
		case strings.HasPrefix(args[i], "-f="):
			files = append(files, strings.TrimPrefix(args[i], "-f="))
		case strings.HasPrefix(args[i], "-f"):
			files = append(files, strings.TrimPrefix(args[i], "-f"))
		}
	}
	return channels, files
}

// projectChannels derives the persistent project configuration without changing the arguments passed to Micromamba.
//   - A YAML environment file owns its channel list; otherwise explicit CLI channels are saved.
//   - The defaults match the original mm-create policy.
func projectChannels(args, defaultChannels []string) []string {
	cliChannels, files := readInstallArgs(args)
	if len(files) > 0 {
		if data, err := os.ReadFile(files[len(files)-1]); err == nil {
			var spec struct {
				Channels []string `yaml:"channels"`
			}
			if yaml.Unmarshal(data, &spec) == nil && len(spec.Channels) > 0 {
				return deduplicate(spec.Channels)
			}
		}
		return deduplicate(defaultChannels)
	}

	channels := deduplicate(cliChannels)
	if len(channels) == 0 {
		return deduplicate(defaultChannels)
	}
	for _, channel := range deduplicate(defaultChannels) {
		if !slices.Contains(channels, channel) {
			channels = append(channels, channel)
		}
	}
	return channels
}

func deduplicate(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

// InstalledVersion returns the version of an installed package, read from the file names in conda-meta.
func (e *Environment) InstalledVersion(packageName string) (string, error) {
	entries, err := os.ReadDir(filepath.Join(e.Root, "conda-meta"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if name, version := parseCondaMetaFilename(entry.Name()); name == packageName {
			return version, nil
		}
	}
	return "", fmt.Errorf("package %q is not installed", packageName)
}

package build

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/libexec"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/utils"
)

// ensureMicromamba provisions the toolchain with micromamba when the host has
// none, so a Conda or script build never starts without it.
func ensureMicromamba(ctx context.Context) error {
	if libexec.Installed("micromamba") {
		return nil
	}
	utils.PrintMessage("Installing micromamba into the self-provisioned toolchain...")
	if err := libexec.EnsureMicromamba(ctx); err != nil {
		return fmt.Errorf("failed to provision micromamba: %w", err)
	}
	return nil
}

// buildConda installs an environment with micromamba and packs it. The
// install -> stage -> pack sequence is the script backend's too, which is why
// both share packOutput.
func (b *BuildObject) buildConda(ctx context.Context) error {
	targetPath := b.tgt.Path
	log := logging.FromContext(ctx)

	if skip, err := checkShouldBuild(b); skip || err != nil {
		b.Cleanup(err != nil) //nolint:errcheck
		return err
	}

	if err := ensureMicromamba(ctx); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	// After the skip check, so an already-installed overlay never triggers a
	// base build it has no use for.
	if err := b.resolveBase(ctx); err != nil {
		return err
	}

	// The solve runs inside the base, so this follows resolveBase. It is the whole
	// cost of knowing the identity in advance, and it saves creating, packing and
	// discarding an environment that is already installed.
	if b.skipIfInstalled(ctx) {
		b.Cleanup(false) //nolint:errcheck
		return nil
	}
	if err := b.refuseSameInUse(func() (meta.KeyRef, error) { return b.PredictIdentity(ctx) }); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	if skip, err := b.createBuildLock(ctx); skip || err != nil {
		b.Cleanup(err != nil) //nolint:errcheck
		return err
	}
	defer b.removeBuildLock()
	preparedPath := b.tgt.Prepared

	log.Info("Building " + b.Label())

	if err := prepareBuildWorkspace(ctx, b); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	if err := b.installConda(ctx); err != nil {
		b.Cleanup(true)
		return err
	}
	b.captureCommonBuildTools(ctx)
	b.captureMicromambaVersion(ctx)

	b.captureCondaExports(ctx)
	b.describeCondaPackage(ctx)

	if err := b.deriveKeys(ctx); err != nil {
		b.Cleanup(true)
		return err
	}

	metaDir, err := stageMetadata(ctx, b)
	if err != nil {
		b.Cleanup(true)
		return err
	}

	if err := b.packOutput(ctx, metaDir, preparedPath); err != nil {
		return err
	}

	utils.ShareWithParentGroup(preparedPath)

	installed, err := b.publish(ctx, preparedPath, targetPath)
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	b.logInstalled(ctx, installed)
	b.Cleanup(false)
	return nil
}

// buildInstallCmd returns the micromamba install command string and any extra bind paths.
// Handles three modes: YAML or spec file, package list, and single package.
func (b *BuildObject) buildInstallCmd() (cmd string, extraBindPaths []string, err error) {
	return b.buildCreateCmd("/cnt/"+b.spec.Image.Name, b.ws.TmpDir)
}

// micromambaEnv confines micromamba to the build's scratch, whatever the
// invoking user's environment sets: the root the create command names, a package
// cache beneath it, and no rc files. Apptainer passes the host environment
// through, so an inherited CONDA_PKGS_DIRS would otherwise choose the cache.
func micromambaEnv() []string {
	return []string{
		"TMPDIR=" + ScratchPath,
		"MAMBA_ROOT_PREFIX=" + ScratchPath,
		"CONDA_PKGS_DIRS=" + ScratchPath + "/pkgs",
		"MAMBA_PKGS_DIRS=" + ScratchPath + "/pkgs",
		"MAMBA_NO_RC=true",
	}
}

// micromambaCmd names the micromamba binary the host runs: the self-provisioned
// one's absolute path, so this never depends on PATH order or a same-named tool
// elsewhere on PATH silently shadowing it. A build container calls it at MicromambaBin.
// Errors when libexec has not been provisioned, rather than falling back to a
// bare "micromamba" that would only fail later as an unattributed shell error.
func micromambaCmd() (string, error) {
	path, ok := libexec.MicromambaPath()
	if !ok {
		return "", libexec.NotInstalledError("micromamba")
	}
	return path, nil
}

// buildCreateCmd returns the micromamba create command for a target prefix and the
// extra bind paths it needs, for a YAML or spec file, a package list or one package.
//
//   - The prefix is a parameter so a dry-run solve can name a throwaway one. It only
//     changes what must be mounted.
//   - --no-rc keeps the solve reproducible: no rc file changes the build.
//   - A spec file is bound alone, read-only. CondaTainer's own list is written into scratch as a Conda list first.
//   - The command runs under a shell, so each value is one word of it.
func (b *BuildObject) buildCreateCmd(prefix, scratch string) (cmd string, extraBindPaths []string, err error) {
	if _, err := micromambaCmd(); err != nil {
		return "", nil, err
	}
	args := []string{MicromambaBin, "create", "-r", ScratchPath, "--no-rc"}
	for _, channel := range conda.Channels() {
		args = append(args, "-c", channel)
	}
	args = append(args, "-y")
	if utils.QuietMode {
		args = append(args, "-q")
	}
	args = append(args, "-p", prefix)

	switch {
	case len(b.packages) > 0:
		for _, pkg := range b.packages {
			args = append(args, strings.ReplaceAll(strings.TrimSpace(pkg), "/", "="))
		}
	case b.buildSource != "":
		absFilePath, err := filepath.Abs(b.buildSource)
		if err != nil {
			return "", nil, fmt.Errorf("failed to get absolute path for %s: %w", b.buildSource, err)
		}
		if file := b.spec.Source.Conda.File; file != nil {
			if list, ok := conda.ForMicromamba(file.Data); ok {
				absFilePath = filepath.Join(scratch, condaListName)
				if err := writeScratchFile(absFilePath, list); err != nil {
					return "", nil, err
				}
			}
		}
		extraBindPaths = []string{readOnlyBind(absFilePath)}
		args = append(args, "-f", absFilePath)
	default:
		args = append(args, b.packageName+"="+b.packageVersion)
	}

	return utils.ShellWords(args), extraBindPaths, nil
}

// captureCondaExports records what was installed, read from the environment itself rather than a second solve: explicit.txt pins the exact files and environment.yml pins names and versions.
//   - They are the Conda app's identity and equivalence.
//   - A failure is a warning, not a build failure: an hour of solving is worth more than the records, and an image without them is recorded as unrecorded.
func (b *BuildObject) captureCondaExports(ctx context.Context) {
	explicit, environment, err := b.condaExports()
	if err != nil {
		logging.FromContext(ctx).Warn("Could not record the installed packages", "name", b.spec.Image.Name, "err", err)
		return
	}
	b.embedSource(SourceFile{Name: conda.ExplicitFileName, Data: explicit})
	b.embedSource(SourceFile{Name: conda.EnvironmentFileName, Data: environment})
}

// condaExports reads the installed prefix and writes the two lists of it.
//   - A package that pip took from a path of this machine cannot be listed, since nobody else has the file.
func (b *BuildObject) condaExports() (explicit, environment []byte, err error) {
	// pip before 22.2 writes no report, and neither does a build without pip packages.
	report, err := os.ReadFile(filepath.Join(b.ws.TmpDir, pipReportName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	installed, err := conda.ReadInstalled(os.DirFS(filepath.Join(b.ws.CntDir, b.spec.Image.Name)), report)
	if err != nil {
		return nil, nil, err
	}
	if local := installed.LocalPip(); len(local) > 0 {
		return nil, nil, fmt.Errorf("pip installed %s from a local path", strings.Join(local, ", "))
	}
	if explicit, err = installed.Explicit(); err != nil {
		return nil, nil, err
	}
	environment, err = installed.Environment(b.spec.Source.Conda.Channels, conda.EnvironmentOptions{})
	return explicit, environment, err
}

// buildPipCmd returns the command that installs the pip packages of an explicit spec, or "" when the build has none.
//   - Micromamba gets only the Conda packages of the list, and pip runs once it is done.
//   - It writes the requirements into the scratch, where the container reads them.
func (b *BuildObject) buildPipCmd() (string, error) {
	file := b.spec.Source.Conda.File
	if file == nil {
		return "", nil
	}
	requirements := conda.PipRequirements(file.Data)
	if len(requirements) == 0 {
		return "", nil
	}
	list := []byte(strings.Join(requirements, "\n") + "\n")
	if err := writeScratchFile(filepath.Join(b.ws.TmpDir, pipListName), list); err != nil {
		return "", err
	}
	args := append([]string{MicromambaBin}, conda.PipCommand("/cnt/"+b.spec.Image.Name, ScratchPath+"/"+pipListName)...)
	if utils.QuietMode {
		args = append(args, "-q")
	}
	return utils.ShellWords(args), nil
}

func writeScratchFile(path string, data []byte) error {
	file, err := utils.CreateFileWritable(path)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

// condaListName is the file in the scratch that lists what Micromamba installs for CondaTainer's own list.
const condaListName = "conda-packages.txt"

// pipListName is the file in the build's scratch that lists what pip installs for an explicit spec.
const pipListName = "pip-packages.txt"

// pipReportName is the file in the build's scratch where pip writes what it installed.
const pipReportName = "pip-report.json"

// condaInstallExecOpts constructs exec.Options for the micromamba run. Installs
// only — the run never sees the output path or binds the images directory.
func (b *BuildObject) condaInstallExecOpts() (exec.Options, error) {
	installCmd, extraBindPaths, err := b.buildInstallCmd()
	if err != nil {
		return exec.Options{}, err
	}
	pipCmd, err := b.buildPipCmd()
	if err != nil {
		return exec.Options{}, err
	}

	var echoPrefix string
	if utils.QuietMode {
		echoPrefix = ": #"
	} else {
		echoPrefix = "echo"
	}

	bashScript := fmt.Sprintf(`
trap 'exit 130' INT TERM
set -e

mkdir -p $TMPDIR
%[1]s "Creating conda environment in image..."
%[2]s
%[3]s

if [ -z "$(ls -A /cnt 2>/dev/null)" ]; then
    %[1]s "Conda environment is empty, nothing to pack."
    exit 1
fi
`, echoPrefix, installCmd, pipCmd)

	opts, err := b.condaExecOpts(bashScript, extraBindPaths)
	opts.EnvSettings = append(opts.EnvSettings, "PIP_REPORT="+ScratchPath+"/"+pipReportName)
	return opts, err
}

// condaExecOpts sites a micromamba run against this build's payload, bound from host directories. installConda is its only caller; solveConda builds its own Options, since a dry-run solve mounts no payload.
//   - It binds micromamba read-only, as script.go does.
//   - It checks libexec.Dir(), never Ensure, so a build cannot trigger a first-time download, and it errors when nothing is provisioned: the bound micromamba would not exist.
func (b *BuildObject) condaExecOpts(bashScript string, extraBindPaths []string) (exec.Options, error) {
	bindPaths := extraBindPaths

	mmBind, ok := micromambaBind()
	if !ok {
		return exec.Options{}, libexec.ErrNotProvisioned
	}
	bindPaths = append(bindPaths, mmBind)

	bindPaths = append(bindPaths,
		b.ws.TmpDir+":"+ScratchPath,
		b.ws.TmpDir+":/tmp",
		b.ws.CntDir+":/cnt",
	)
	workdir, err := b.containDir()
	if err != nil {
		return exec.Options{}, err
	}
	return exec.Options{
		BaseImage:      b.spec.Base,
		Overlays:       []string{},
		BindPaths:      bindPaths,
		EnvSettings:    micromambaEnv(),
		Command:        []string{"/bin/bash", "-c", bashScript},
		HidePrompt:     true,
		WritableImg:    false,
		Isolated:       true,
		Workdir:        workdir,
		StopAll:        true,
		ApptainerFlags: []string{"--writable-tmpfs"},
		PassThruStdin:  true,
	}, nil
}

// installConda populates the payload with micromamba. The caller is responsible
// for calling Cleanup(true) if an error is returned.
func (b *BuildObject) installConda(ctx context.Context) error {
	opts, err := b.condaInstallExecOpts()
	if err != nil {
		return err
	}

	logging.FromContext(ctx).Debug("installing conda environment",
		"name", b.spec.Image.Name, "overlays", opts.Overlays, "bindPaths", opts.BindPaths)

	bin, err := exec.RunWithBin(ctx, opts, exec.IOFromContext(ctx))
	b.apptainerBin = bin
	if err != nil {
		if interrupted(err) {
			return ErrBuildCancelled
		}
		return stepFailed("the Conda install", err)
	}

	return nil
}

// predictCondaIdentity derives the identity this Conda build will produce, by solving without installing.
//   - Identity hashes the canonical explicit.txt, whose content is the link and SHA-256 of each package, and `micromamba create --dry-run --json` reports exactly those.
//   - Both files are written by conda.Installed, which captureCondaExports also uses, so one artifact cannot have two identities.
//   - What pip would install is not in the solve, and a list without SHA-256 gives a solve without them. Neither has a prediction.
func (b *BuildObject) predictCondaIdentity(ctx context.Context) (meta.KeyRef, error) {
	if file := b.spec.Source.Conda.File; file != nil && conda.ListsPip(file.Data) {
		return meta.KeyRef{}, fmt.Errorf("%w: %s lists pip packages", ErrNoPrediction, file.Name)
	}
	packages, err := b.solveConda(ctx)
	if err != nil {
		return meta.KeyRef{}, fmt.Errorf("%w: %v", ErrNoPrediction, err)
	}
	return b.solvedIdentity(packages)
}

// solvedIdentity is the identity of a build that installs exactly packages.
func (b *BuildObject) solvedIdentity(packages []conda.Package) (meta.KeyRef, error) {
	for _, pkg := range packages {
		if pkg.SHA256 == "" {
			return meta.KeyRef{}, fmt.Errorf("%w: the solve gives no SHA-256 for %s", ErrNoPrediction, pkg.Name)
		}
	}
	solved := conda.Installed{Packages: packages}
	explicit, err := solved.Explicit()
	if err != nil {
		return meta.KeyRef{}, fmt.Errorf("%w: %v", ErrNoPrediction, err)
	}
	environment, err := solved.Environment(b.spec.Source.Conda.Channels, conda.EnvironmentOptions{})
	if err != nil {
		return meta.KeyRef{}, fmt.Errorf("%w: %v", ErrNoPrediction, err)
	}

	// A manifest copy carrying the sources this build would embed. b is left
	// untouched: the real capture happens against the installed environment.
	manifest := b.Manifest()
	manifest.Keys = meta.Keys{}
	manifest.Source.Files = append(manifest.Source.Files,
		conda.ExplicitFileName, conda.EnvironmentFileName)
	sources := b.keySources()
	sources[conda.ExplicitFileName] = explicit
	sources[conda.EnvironmentFileName] = environment

	derived, err := key.Generate(manifest, sources)
	if err != nil {
		return meta.KeyRef{}, fmt.Errorf("%w: %v", ErrNoPrediction, err)
	}
	return derived.Identity.Ref, nil
}

// solveConda runs the build's own create command as a dry run and returns what it would install.
//   - It provisions micromamba first if the host has none.
//   - It mounts none of the build workspace, which does not exist yet, and binds only the producer's scratch root so downloaded repodata is reused by the build that follows.
//   - Its output is kept and shown only on failure: a solve is a question asked on the way to a decision, and mount chatter would read as a started build.
func (b *BuildObject) solveConda(ctx context.Context) ([]conda.Package, error) {
	if err := ensureMicromamba(ctx); err != nil {
		return nil, err
	}
	// mkdir only — never prepareBuildWorkspace, which would create the scratch
	// image this deliberately does without.
	if err := ensureWorkspaceRoot(b); err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp(b.ws.Root, "solve-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck
	cmd, extraBindPaths, err := b.buildCreateCmd(ScratchPath+"/solve", scratch)
	if err != nil {
		return nil, err
	}

	mmBind, ok := micromambaBind()
	if !ok {
		return nil, libexec.ErrNotProvisioned
	}
	workdir, err := b.containDir()
	if err != nil {
		return nil, err
	}
	opts := exec.Options{
		BaseImage:      b.spec.Base,
		Overlays:       []string{},
		BindPaths:      append(extraBindPaths, mmBind, b.ws.Root+":"+ScratchPath),
		EnvSettings:    micromambaEnv(),
		Command:        []string{"/bin/bash", "-c", cmd + " --dry-run --json"},
		HidePrompt:     true,
		WritableImg:    false,
		Isolated:       true,
		Workdir:        workdir,
		StopAll:        true,
		ApptainerFlags: []string{"--writable-tmpfs"},
		PassThruStdin:  false,
	}

	// Every stream is the caller's own buffer, so exec.Run stays silent: it writes
	// to a terminal only through writers it is handed.
	var out, errOut bytes.Buffer
	if err := exec.Run(ctx, opts, exec.IO{Stdout: &out, Stderr: &errOut}); err != nil {
		if detail := strings.TrimSpace(errOut.String()); detail != "" {
			return nil, fmt.Errorf("%w: %s", err, detail)
		}
		return nil, err
	}

	// Micromamba prefixes the JSON with progress on some versions, so start at
	// the document rather than assuming the stream is clean.
	data := out.Bytes()
	if i := bytes.IndexByte(data, '{'); i > 0 {
		data = data[i:]
	}
	var report conda.DryRun
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, fmt.Errorf("cannot read the solve: %w", err)
	}
	packages := report.Resolved()
	if len(packages) == 0 {
		return nil, fmt.Errorf("the solve resolved no packages")
	}
	return packages, nil
}

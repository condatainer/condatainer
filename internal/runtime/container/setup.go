// Package container turns a request for overlays into what an Apptainer launch
// needs: resolved overlay paths, root selection, binds, environment and GPU flags.
package container

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/libexec"
	"github.com/condatainer/condatainer/internal/utils"
)

var (
	commonEnvVars = []string{
		"LC_ALL=C.UTF-8",
		"LANG=C.UTF-8",
	}
)

// SetupConfig holds all configuration needed to set up a container
type SetupConfig struct {
	Overlays       []string // Overlay paths (will be resolved)
	WritableImg    bool     // Whether .img overlays should be writable
	EnvSettings    []string // User-specified environment variables (KEY=VALUE format)
	BindPaths      []string // User-specified bind paths
	ApptainerFlags []string // Additional apptainer flags to pass through
	GpuRequested   bool     // A script explicitly requires a GPU; forces detection past autoload_gpu:false

	// Isolated launches with --contain, so the host's home, current directory and temp directories are not shared.
	//   - Only BindPaths are bound, and the host's credential variables are removed.
	//   - Workdir is a host directory that backs the container's /tmp, /var/tmp and home.
	Isolated bool
	Workdir  string
}

// ErrNoWorkdir reports an isolated launch with no directory to back its /tmp and home.
var ErrNoWorkdir = errors.New("an isolated launch needs a work directory")

// SetupResult contains all the processed configuration ready for container execution
type SetupResult struct {
	Root           string            // Exec root pulled out of Overlays, "" if none requested (see Root selection)
	Overlays       []string          // Resolved and ordered overlay paths without a :ro or :rw, Root excluded
	OverlayArgs    []string          // Overlay paths as --overlay takes them, bare or with :ro
	EnvList        []string          // Complete environment variable list
	EnvNotes       map[string]string // Environment variable notes for display
	UnsetEnv       []string          // Host variables removed from the launch environment
	Diagnostics    []Diagnostic      // Non-fatal messages for callers to present or log
	BindPaths      []string          // Deduplicated bind paths
	ApptainerFlags []string          // Apptainer flags including GPU flags
	LastImg        string            // Path to the writable .img overlay if present
	WritableImg    bool              // Whether LastImg is mounted writable
	EnvMounted     bool              // A conda environment is mounted at /cnt_env, in any form: LastImg's .img or a read-only env-typed .sqf
}

// Diagnostic is a non-fatal setup message returned to presentation layers.
type Diagnostic struct {
	Level   string
	Message string
}

// Setup processes all container configuration and returns a ready-to-use result
func Setup(cfg SetupConfig) (*SetupResult, error) {
	if cfg.Isolated && cfg.Workdir == "" {
		return nil, ErrNoWorkdir
	}
	// Resolve overlay paths
	overlays, err := ResolveOverlayPaths(cfg.Overlays)
	if err != nil {
		return nil, err
	}

	for _, overlay := range overlays {
		if err := CheckFormat(overlay); err != nil {
			return nil, fmt.Errorf("%s %w", cleanOverlayPath(overlay), err)
		}
	}

	// The exec root, if requested, is pulled out of the requested order first.
	// It still contributes its environment, as the lowest layer.
	root, mountOverlays, snapshotDiagnostics, err := combine(overlays)
	if err != nil {
		return nil, err
	}

	// Layer what's left for mounting — see orderOverlays.
	mountOverlays = orderOverlays(mountOverlays)

	// PATH and the variables follow the same layers, so what is mounted on top
	// is also found first.
	layers := slices.Clone(mountOverlays)
	if root != "" {
		layers = slices.Insert(layers, 0, root)
	}

	// Process overlays and check availability
	overlayArgs := make([]string, 0, len(mountOverlays))
	var lastImg string
	var envMounted bool
	var imageDiagnostics []Diagnostic
	for i, requested := range mountOverlays {
		ol := cleanOverlayPath(requested)
		mountOverlays[i] = ol
		if utils.IsWritableLayer(ol) {
			lastImg = ol
			envMounted = true
			cfg.WritableImg = mountsWritable(requested, cfg.WritableImg)

			// A staging directory has no file to lock.
			if utils.FileExists(ol) && !utils.DirExists(ol) {
				if err := image.CheckAvailable(ol, cfg.WritableImg); err != nil {
					return nil, err
				}
				if cfg.WritableImg {
					if clean, err := ext3.ShutDownCleanly(ol); err == nil && !clean {
						imageDiagnostics = append(imageDiagnostics, Diagnostic{
							Level:   "warn",
							Message: fmt.Sprintf("%s was not shut down cleanly. Run `condatainer overlay check %s` to check it.", filepath.Base(ol), utils.ShellWord(ol)),
						})
					}
				}
			}
		} else if isEnvSnapshotSqf(ol) {
			envMounted = true
		}

		overlayArgs = append(overlayArgs, FormatOverlayMount(requested, cfg.WritableImg))
	}

	// Build environment variables
	envList, envNotes, diagnostics := buildEnvironment(layers, lastImg, envMounted, cfg)
	diagnostics = slices.Concat(snapshotDiagnostics, imageDiagnostics, mixedSystems(layers), diagnostics)

	// Build bind paths
	var bindPaths []string
	if !cfg.Isolated {
		if err := CheckDirs(cfg.BindPaths); err != nil {
			return nil, err
		}
		bindPaths = BindPaths()
	}
	bindPaths = append(bindPaths, cfg.BindPaths...)
	// The toolchain is bound whole at BoundLibexecDir, so a program inside the
	// container reaches the micromamba and the apptainer installed there.
	if dir, ok := libexec.Dir(); ok && !cfg.Isolated {
		bindPaths = append(bindPaths, dir+":"+BoundLibexecDir)
	}
	bindPaths = DeduplicateBindPaths(bindPaths)

	// Detect GPU flags
	apptainerFlags := append([]string{}, DetectGPUFlags(cfg.GpuRequested)...)
	unsetEnv := slices.Concat(hostEnvUnset, homeFolderEnvUnset(envMounted, cfg.Isolated), noEvalEnv)
	if cfg.Isolated {
		apptainerFlags = append(apptainerFlags, "--contain", "--workdir", cfg.Workdir)
		unsetEnv = slices.Concat(unsetEnv, isolatedEnvUnset, CredentialEnv(os.Environ()))
	} else {
		apptainerFlags = append(apptainerFlags, replacedHomeFlags(cfg.ApptainerFlags)...)
	}
	apptainerFlags = append(apptainerFlags, cfg.ApptainerFlags...)

	return &SetupResult{
		Root:           root,
		Overlays:       mountOverlays,
		OverlayArgs:    overlayArgs,
		EnvList:        envList,
		EnvNotes:       envNotes,
		UnsetEnv:       unsetEnv,
		Diagnostics:    diagnostics,
		BindPaths:      bindPaths,
		ApptainerFlags: apptainerFlags,
		LastImg:        lastImg,
		WritableImg:    lastImg != "" && cfg.WritableImg,
		EnvMounted:     envMounted,
	}, nil
}

// noUserSite makes Python and pip skip the packages in the home directory.
const noUserSite = "PYTHONNOUSERSITE"

// unsetsVariable reports whether the .env of a writable overlay has an unset line for name. It is false when img is "".
func unsetsVariable(img, name string) bool {
	if img == "" {
		return false
	}
	sidecar, _, _ := readEnvSidecar(img)
	return slices.Contains(sidecar.Unset, name)
}

// buildEnvironment constructs the complete environment variable list from the
// overlays, lowest layer first.
func buildEnvironment(overlays []string, lastImg string, envMounted bool, cfg SetupConfig) ([]string, map[string]string, []Diagnostic) {
	// Collect overlay environment variables (from .env files)
	configs, notes, diagnostics := CollectOverlayEnv(overlays)
	envKeys := make([]string, 0, len(configs))
	for key := range configs {
		envKeys = append(envKeys, key)
	}
	sort.Strings(envKeys)

	// The host's come first, so an overlay's or the user's value of the same variable wins
	var envList []string
	if !cfg.Isolated {
		envList = KeptHostEnv(os.Environ(), cfg.ApptainerFlags)
	}
	// A default before the overlays' variables, so a .env can set another value or unset it
	if envMounted && !unsetsVariable(lastImg, noUserSite) {
		envList = append(envList, noUserSite+"=1")
	}
	for _, key := range envKeys {
		envList = append(envList, fmt.Sprintf("%s=%s", key, configs[key]))
	}

	// Add layer tracking
	layer := 0
	if raw := os.Getenv("CNT_LEVEL"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 {
			layer = parsed
		}
	}
	layer++
	ps1Prefix := "CNT"
	if layer > 1 {
		ps1Prefix = fmt.Sprintf("CNT_%d", layer)
	}

	// Build PATH
	pathEnv := BuildPathEnv(overlays)

	// Add standard environment variables
	envList = append(envList,
		fmt.Sprintf("PATH=%s", pathEnv),
		fmt.Sprintf("PS1=%s \\[\\e[0;34m\\]\\w\\[\\e[0m\\]> ", ps1Prefix),
	)
	envList = append(envList, commonEnvVars...)

	// A default, which a user's setting below can change
	if envMounted {
		envList = append(envList, "RETICULATE_PYTHON=/cnt_env/bin/python")
	}

	// Add user-specified environment variables
	for _, setting := range cfg.EnvSettings {
		// Spaces at the end belong to the value
		setting = strings.TrimLeftFunc(setting, unicode.IsSpace)
		if setting == "" {
			continue
		}
		envList = append(envList, setting)
	}

	// Runtime-owned markers go last so user-provided environment settings
	// cannot redirect management commands away from the mounted image.
	envList = append(envList, fmt.Sprintf("CNT_LEVEL=%d", layer))
	if envMounted {
		// A read-only env-typed .sqf with no paired .img has nothing to write
		// to, regardless of cfg.WritableImg — only the writable .img itself
		// can make CNT_CONDA_WRITABLE true.
		writable := "0"
		if lastImg != "" && cfg.WritableImg {
			writable = "1"
		}
		if len(conda.Channels()) > 0 {
			envList = append(envList, "CNT_CONDA_CHANNELS="+strings.Join(conda.Channels(), "|"))
		}
		envList = append(envList,
			"CNT_CONDA_ROOT=/cnt_env",
			"CONDA_PREFIX=/cnt_env",
			"CONDA_DEFAULT_ENV=/cnt_env",
			"MAMBA_ROOT_PREFIX=/cnt_env",
			"CNT_CONDA_WRITABLE="+writable,
		)
	}

	if v := nestedRootEnv(os.Getenv("CNT_ROOT"), config.GetRootDir()); v != "" {
		envList = append(envList, v)
	}
	// A condatainer inside is told where the toolchain is bound, since a
	// per-user install has no root for it to find the toolchain from.
	if _, ok := libexec.Dir(); ok {
		envList = append(envList, "CNT_LIBEXEC="+BoundLibexecDir)
	}

	// Prepare environment notes for display
	envNotes := make(map[string]string)
	for key, value := range configs {
		note := notes[key]
		if note == "" {
			note = value
		}
		envNotes[key] = note
	}
	if envMounted {
		envNotes["CNT_CONDA_ROOT"] = "/cnt_env"
		if lastImg != "" && cfg.WritableImg {
			envNotes["CNT_CONDA_WRITABLE"] = "1"
		} else {
			envNotes["CNT_CONDA_WRITABLE"] = "0"
		}
	}

	return envList, envNotes, diagnostics
}

// nestedRootEnv is the CNT_ROOT setting for the container, or "" when none is
// needed: the bound executable cannot detect the root from its own path, so a
// root found that way is handed over unless CNT_ROOT is already set.
func nestedRootEnv(inherited, root string) string {
	if inherited != "" || root == "" {
		return ""
	}
	return "CNT_ROOT=" + root
}

// ErrOverlayPath marks an overlay path Apptainer cannot take: it splits an --overlay value at commas and colons.
var ErrOverlayPath = errors.New("an overlay path cannot contain a comma or a colon")

// CheckOverlayPath refuses a path that no overlay can be mounted from.
func CheckOverlayPath(path string) error {
	if strings.ContainsAny(path, ",:") {
		return fmt.Errorf("%s: %w", path, ErrOverlayPath)
	}
	return nil
}

// CheckOverlays is Setup's refusal of overlays that cannot be mounted together, for a caller that starts the container later.
//   - Each is the path of a file that is there. It takes no lock.
func CheckOverlays(overlays []string) error {
	_, _, _, err := combine(overlays)
	return err
}

// combine tells the exec root among overlays from the ones to mount, with the snapshot of a writable .img added.
//   - It refuses two .img or two .sif files, two overlays of which one would hide the other, and a path Apptainer splits.
//   - The snapshot is added first, so it is checked and ordered like an overlay the caller listed.
func combine(overlays []string) (root string, mounted []string, notes []Diagnostic, err error) {
	if err := ensureSingleImage(overlays); err != nil {
		return "", nil, nil, err
	}
	if err := ensureAtMostOneSif(overlays); err != nil {
		return "", nil, nil, err
	}
	overlays, notes = autoloadSnapshot(overlays)
	preloadRuntimes(overlays)
	if err := ensureDistinctPrefixes(overlays); err != nil {
		return "", nil, nil, err
	}
	root, mounted = selectRoot(overlays)
	for _, overlay := range mounted {
		if err := CheckOverlayPath(cleanOverlayPath(overlay)); err != nil {
			return "", nil, nil, err
		}
	}
	return root, mounted, notes, nil
}

// ErrImageOwner marks a writable .img whose files belong to a user the run cannot write as.
var ErrImageOwner = errors.New("image files are owned by another user")

// ownerError is a message written for the reader that still matches ErrImageOwner with errors.Is.
type ownerError struct{ msg string }

func (e *ownerError) Error() string { return e.msg }
func (e *ownerError) Unwrap() error { return ErrImageOwner }

// CheckImageOwner refuses a writable .img whose files belong to another user, root included.
//   - The current user is the owner a container writes as, so a user who is root may use files of root.
//   - An owner that cannot be read is not refused.
//   - The error names `overlay chown`, which fixes it.
func CheckImageOwner(img string, writable bool) error {
	if img == "" || !writable {
		return nil
	}
	uid, ok := ext3.ImageOwnerUID(img)
	if !ok || uid == os.Getuid() {
		return nil
	}
	owner := fmt.Sprintf("uid %d", uid)
	if uid == 0 {
		owner = "root"
	}
	return &ownerError{fmt.Sprintf(
		"The files in %s belong to %s, not you (uid %d). Run `condatainer overlay chown %s` to take ownership of them.",
		filepath.Base(img), owner, os.Getuid(), utils.ShellWord(img))}
}

// ensureSingleImage checks that at most one .img overlay is specified
func ensureSingleImage(overlays []string) error {
	var imgs []string
	for _, overlay := range overlays {
		if path := cleanOverlayPath(overlay); utils.IsWritableLayer(path) {
			imgs = append(imgs, path)
		}
	}
	if len(imgs) > 1 {
		return fmt.Errorf("only one .img overlay is allowed, found %d: %s", len(imgs), strings.Join(imgs, ", "))
	}
	return nil
}

// selectRoot pulls the exec root out of overlays, to be run instead of mounted with --overlay.
//   - A .sif wins unconditionally: ensureAtMostOneSif guarantees at most one, and root is its only use.
//   - Otherwise the first os-typed entry in the requested order wins.
//   - TypeEnv never supplies one, since an environment's identity presupposes a root.
//   - The root is a path, so it is returned without a :ro or :rw suffix.
func selectRoot(overlays []string) (root string, rest []string) {
	if root, rest := selectRootWith(overlays, func(p string) bool { return utils.IsSif(p) }); root != "" {
		return root, rest
	}
	return selectRootWith(overlays, isRootEligible)
}

// selectRootWith is selectRoot over an eligibility lookup, so the rule can be
// exercised without a real image to read metadata out of.
func selectRootWith(overlays []string, eligible func(string) bool) (root string, rest []string) {
	rest = make([]string, 0, len(overlays))
	for _, overlay := range overlays {
		if root == "" && eligible(cleanOverlayPath(overlay)) {
			root = cleanOverlayPath(overlay)
			continue
		}
		rest = append(rest, overlay)
	}
	return root, rest
}

// isRootEligible reports whether an image can be run as a container root.
//   - An os can.
//   - A plain Apptainer .sif can too, with or without condatainer metadata: it is Apptainer's own self-sufficient root format.
//   - An image with no readable metadata otherwise degrades to app, so it stays an ordinary overlay.
func isRootEligible(path string) bool {
	if utils.IsWritableLayer(path) {
		return false
	}
	if utils.IsSif(path) {
		return true
	}
	rt, err := meta.ReadRuntime(path)
	return err == nil && rt.Type == artifact.TypeOS
}

// ensureAtMostOneSif checks that at most one .sif overlay is requested — a
// .sif's only valid use is the exec root, and two of them cannot both be it.
func ensureAtMostOneSif(overlays []string) error {
	var sifs []string
	for _, overlay := range overlays {
		if path := cleanOverlayPath(overlay); utils.IsSif(path) {
			sifs = append(sifs, path)
		}
	}
	if len(sifs) > 1 {
		return fmt.Errorf("only one .sif overlay is allowed, found %d: %s", len(sifs), strings.Join(sifs, ", "))
	}
	return nil
}

// preloadRuntimes reads at once the runtime.json of every overlay a launch reads it from: all but a writable layer.
func preloadRuntimes(overlays []string) {
	paths := make([]string, 0, len(overlays))
	for _, overlay := range overlays {
		if path := cleanOverlayPath(overlay); !utils.IsWritableLayer(path) {
			paths = append(paths, path)
		}
	}
	meta.PreloadRuntimes(paths)
}

// HasRequestedRoot reports whether overlays (as given to SetupConfig.Overlays)
// already names a root-eligible image. Callers that must decide whether to
// build the configured default root before Setup runs — because Setup itself
// cannot: building one is internal/build's job, and this package cannot
// import that without a cycle — call this first and skip the build when it
// answers true.
func HasRequestedRoot(overlays []string) bool {
	resolved, err := ResolveOverlayPaths(overlays)
	if err != nil {
		return false
	}
	preloadRuntimes(resolved)
	for _, overlay := range resolved {
		if isRootEligible(cleanOverlayPath(overlay)) {
			return true
		}
	}
	return false
}

// ensureDistinctPrefixes refuses a mount where two images claim one /cnt/<name> subtree.
//   - Overlays are disjoint subtrees, not stacked diffs: the later mount wins the whole subtree and the earlier one contributes nothing while both still reach PATH and the environment.
//   - That is a wrong container that looks like a working one, so it is an error.
//   - The case it catches is two builds of one name, such as a project's restored copy
//     and a flat install.
//   - An os image and an image with no readable metadata record no prefix and are exempt.
//   - The same file named twice is redundant, not a collision.
//   - A writable .img is exempt: it has no identity, at most one exists, and it sits on
//     top of the env-typed .sqf. Two env-typed .sqfs still collide.
func ensureDistinctPrefixes(overlays []string) error {
	return distinctPrefixes(overlays, func(path string) string {
		contribution, _ := resolveImage(path)
		return contribution.Prefix
	})
}

// distinctPrefixes is ensureDistinctPrefixes over a prefix lookup, so the rule
// can be exercised without a real image to read metadata out of.
func distinctPrefixes(overlays []string, prefixOf func(string) string) error {
	claimed := map[string]string{}
	for _, overlay := range overlays {
		path := cleanOverlayPath(overlay)
		if utils.IsWritableLayer(path) {
			continue
		}
		prefix := prefixOf(path)
		if prefix == "" {
			continue
		}
		held, taken := claimed[prefix]
		if !taken {
			claimed[prefix] = path
			continue
		}
		if held == path {
			continue
		}
		// Only an environment claims EnvPrefix — a frozen one records it — so
		// the collision there is the one the user already has a word for, and
		// prefixes are not it.
		if prefix == meta.EnvPrefix {
			return fmt.Errorf("%s and %s are both environment snapshots; mount one at a time",
				held, path)
		}
		return fmt.Errorf("%s and %s both install to %s; one would hide the other",
			held, path, prefix)
	}
	return nil
}

// autoloadSnapshot appends a writable .img's paired env-typed .sqf
// (LookupSnapshot) to overlays, unless one is already present in the list or
// the paired slot is Blocked by something that isn't a snapshot — autoload
// never guesses, it just leaves the .img to mount alone in that case.
func autoloadSnapshot(overlays []string) ([]string, []Diagnostic) {
	var imgPath string
	for _, overlay := range overlays {
		if path := cleanOverlayPath(overlay); utils.IsImg(path) {
			imgPath = path
			break
		}
	}
	if imgPath == "" {
		return overlays, nil
	}

	lookup := LookupSnapshot(imgPath)
	if lookup.Path == "" {
		return overlays, nil
	}
	for _, overlay := range overlays {
		if cleanOverlayPath(overlay) == lookup.Path {
			return overlays, nil // already given explicitly
		}
	}

	// lookup.Path is always in the same directory as imgPath (LookupSnapshot's
	// own invariant), so only its filename is shown — the full path would just
	// repeat imgPath's directory back. imgPath stays full: unlike a filename,
	// callers here (CLI, dashboard, job logs) have no shared notion of "cwd"
	// to shorten it against.
	diagnostic := Diagnostic{
		Level: "note",
		Message: fmt.Sprintf("autoloaded snapshot %s beside %s",
			filepath.Base(lookup.Path), imgPath),
	}
	return append(overlays, lookup.Path), []Diagnostic{diagnostic}
}

// orderOverlays layers overlays for mounting: os overlays first (their own
// relative order preserved), then app/data (again in its own relative
// order), then the one env-typed .sqf present (autoloaded or explicit), then
// a writable .img last. Called on what's left after selectRoot has already
// pulled the exec root out, so this never decides which overlay becomes root
// — only how the rest stack once mounted.
func orderOverlays(overlays []string) []string {
	var img, envSqf string
	var osOverlays, others []string
	for _, overlay := range overlays {
		path := cleanOverlayPath(overlay)
		switch {
		case utils.IsWritableLayer(path):
			img = overlay
		case envSqf == "" && isEnvSnapshotSqf(path):
			envSqf = overlay
		case isOsOverlay(path):
			osOverlays = append(osOverlays, overlay)
		default:
			others = append(others, overlay)
		}
	}

	ordered := make([]string, 0, len(overlays))
	ordered = append(ordered, osOverlays...)
	ordered = append(ordered, others...)
	if envSqf != "" {
		ordered = append(ordered, envSqf)
	}
	if img != "" {
		ordered = append(ordered, img)
	}
	return ordered
}

// isOsOverlay reports whether path's metadata records Type == artifact.TypeOS.
func isOsOverlay(path string) bool {
	rt, err := meta.ReadRuntime(path)
	return err == nil && rt.Type == artifact.TypeOS
}

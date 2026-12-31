package lock

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	artifactcache "github.com/condatainer/condatainer/internal/artifact/cache"
	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrNoCandidate reports that nothing local answers a pin.
var ErrNoCandidate = errors.New("no overlay matches")

// PinOptions tunes candidate discovery.
type PinOptions struct {
	// SearchDirs overrides where installed builds are looked up, which is SearchDirs of the project.
	SearchDirs []string
	// Type is the type the pinned overlay must have. Empty takes any, unless the request has a type=.
	Type artifact.Type
}

// Pinned is what one pin resolved to.
type Pinned struct {
	// Request is the canonical pin key.
	Request string
	// Artifact is the vendored directory, relative to the lock directory.
	Artifact string
	// Arch is the architecture the artifact was built for, or noarch.
	Arch string
	// Path is the image the records came out of. Recorded nowhere: it is
	// machine-local, and reported only so a user can see what was read.
	Path     string
	Name     string
	Identity meta.KeyRef
	// Vendored are every artifact directory this pin wrote or confirmed,
	// the pinned artifact plus its transitive closure, sorted.
	Vendored []string
	// Others are the installed identities answering the same name that this did
	// not take, in search order. Empty unless PinAll filled them in.
	Others []store.Candidate
	// Manual records the pin as one the project stated rather than one a #DEP:
	// produced, so a rescan cannot sweep it. Set by the caller, which is the only
	// layer that knows whether anything declares the request.
	Manual bool
	// Shadowed is the root-relative key of a file that also exists and answers the same declaration, which this pin did not take. Empty when the declaration has one reading.
	Shadowed string
}

// within is o looking up installed builds for the project at root.
func (o PinOptions) within(root string) PinOptions {
	if o.SearchDirs == nil {
		o.SearchDirs = SearchDirs(root)
	}
	return o
}

// Pin resolves one request to an exact local artifact and vendors its source
// closure. It does not publish; the caller does, last, so a failure leaves the old lock intact.
//
//   - target is an identity: `scheme@sha256:<hex>`, a full SHA or an unambiguous prefix.
//   - It is optional for a name request and refused for a path request.
//   - A file is never named: restore and push find artifacts by identity.
func Pin(root, request, target string, opts PinOptions) (*Pinned, error) {
	if typed, reason := ParseDeclaration(strings.TrimSpace(request)); reason == "" && typed.Dep.Type != "" {
		opts.Type = typed.Dep.Type
	}
	request, err := CanonicalRequest(request)
	if err != nil {
		return nil, err
	}
	if reason := pinnableRequest(request); reason != "" {
		return nil, utils.Refuse(ErrInvalid, "%s", reason)
	}
	candidate, err := resolveCandidate(root, request, target, opts)
	if err != nil {
		return nil, err
	}
	if reason := satisfies(request, candidate.Name); reason != "" {
		return nil, utils.Refuse(ErrInvalid, "%s", reason)
	}
	if opts.Type != "" {
		if _, why := ofType([]store.Candidate{candidate}, opts.Type); why != "" {
			return nil, utils.Refuse(ErrNoCandidate, "%s", why)
		}
	}

	scratch, err := config.EnsureTmpDir()
	if err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp(scratch, "cnt-select-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging) //nolint:errcheck

	// One extraction, not one read per file: every archive read spawns a process.
	if err := image.ExtractDir(candidate.Path, "/"+meta.DirName, staging); err != nil {
		return nil, fmt.Errorf("cannot read metadata from %s: %w", candidate.Path, err)
	}
	metaDir := filepath.Join(staging, meta.DirName)

	vendored, arch, err := vendorClosure(root, metaDir, candidate)
	if err != nil {
		return nil, err
	}
	sort.Strings(vendored)

	return &Pinned{
		Request:  request,
		Artifact: EntryPath(capsule.EntryName(candidate.Name, candidate.Identity.Digest())),
		Arch:     arch,
		Path:     candidate.Path,
		Name:     candidate.Name,
		Identity: candidate.Identity,
		Vendored: vendored,
	}, nil
}

// CanonicalRequest normalizes what a caller typed into the key a scan produces.
//   - It uses the grammar of #DEP:, so `overlays/tool.sqf` means the same on the command line and in a script.
//   - A `path:` key is taken as written.
//   - Nothing on disk is read.
func CanonicalRequest(request string) (string, error) {
	request = strings.TrimSpace(request)
	if request == "" {
		return "", utils.Refuse(ErrInvalid, "the request is empty")
	}
	if strings.HasPrefix(request, PathPrefix) {
		return request, nil
	}
	parsed, reason := ParseDeclaration(request)
	if reason != "" {
		return "", utils.Refuse(ErrInvalid, "%s", reason)
	}
	return parsed.Key, nil
}

// resolveCandidate finds the one artifact a request pins.
//
// A path request with no identity reads the file it names, which is the only way
// to select one: the project may call that file anything, while identity lookup
// applies the flat-name rule and would refuse overlays/combined.sqf for not
// being testdata--combined--1.0.sqf.
func resolveCandidate(root, request, target string, opts PinOptions) (store.Candidate, error) {
	opts = opts.within(root)
	target = strings.TrimSpace(target)
	if destination, isPath := strings.CutPrefix(request, PathPrefix); isPath {
		if target != "" {
			return store.Candidate{}, utils.Refuse(ErrInvalid,
				"%s already names the file it means, so it takes no identity", request)
		}
		file := filepath.Join(root, filepath.FromSlash(destination))
		if _, err := os.Lstat(file); errors.Is(err, fs.ErrNotExist) {
			return store.Candidate{}, utils.Refuse(ErrNoCandidate, "no file at %s", destination)
		}
		return candidateFromPath(file)
	}
	if target == "" {
		candidate, _, err := resolveByName(request, opts)
		return candidate, err
	}
	if looksLikePath(target) {
		return store.Candidate{}, utils.Refuse(ErrInvalid,
			"%s is a file, and a pin names an identity. Install it into an images root to select it by identity, or keep it in the project and declare it as a path",
			target)
	}
	query, err := store.ParseIdentityQuery(target)
	if err != nil {
		return store.Candidate{}, err
	}
	name, err := requestName(request)
	if err != nil {
		return store.Candidate{}, err
	}
	// Every copy in every readable root is a candidate, not just the nearest
	// one: a pin names an exact artifact, and nearest-first name
	// resolution would hide the copy the user meant.
	candidate, _, err := store.ResolveIdentity(name, query, opts.SearchDirs)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Candidate{}, utils.Refuse(ErrNoCandidate, "%s has no installed build %s", name, target)
		}
		return store.Candidate{}, err
	}
	return candidate, nil
}

// installedVersionsAdmitted lists the installed artifacts, as name/version and oldest first, that a request admits: a shorter version prefix such as star/2.7, or a range. With opts.Type, only those of that type.
func installedVersionsAdmitted(request string, opts PinOptions) []string {
	want, err := module.ParseDep(request)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var found []string
	for _, candidate := range store.Scan(store.ScanOptions{Dirs: opts.SearchDirs}).Candidates {
		have, err := module.ParseDep(candidate.Name)
		if err != nil || have.Name != want.Name || seen[candidate.Name] || !want.Satisfies(have.Version) {
			continue
		}
		if opts.Type != "" {
			if kept, _ := ofType([]store.Candidate{candidate}, opts.Type); len(kept) == 0 {
				continue
			}
		}
		seen[candidate.Name] = true
		found = append(found, candidate.Name)
	}
	sort.Slice(found, func(i, j int) bool {
		a, _ := module.ParseDep(found[i])
		b, _ := module.ParseDep(found[j])
		return utils.CompareVersions(a.Version, b.Version) < 0
	})
	return found
}

// resolveByName finds the artifact a name request means with no identity given, and reports the other installed identities for that name.
//   - It searches in the configured order, so a project pins what the name would mount outside a project.
//   - With opts.Type, only the copies of that type are candidates.
//   - Within one root the flat name--version file wins: the store's destination rule puts exactly one identity there.
func resolveByName(request string, opts PinOptions) (store.Candidate, []store.Candidate, error) {
	name, err := requestName(request)
	if err != nil {
		return store.Candidate{}, nil, err
	}
	report := store.Scan(store.ScanOptions{Dirs: opts.SearchDirs, Name: name})
	if len(report.Candidates) == 0 {
		if note := report.Unusable(); note != "" {
			return store.Candidate{}, nil, utils.Refuse(ErrNoCandidate, "%s is installed but cannot be pinned:\n%s", name, note)
		}
		if versions := installedVersionsAdmitted(request, opts); len(versions) > 0 {
			return store.Candidate{}, nil, utils.Refuse(ErrNoCandidate, "%s is not a full version. Installed: %s. Write one in the script",
				request, strings.Join(versions, ", "))
		}
		if dep, err := module.ParseDep(request); err == nil && dep.Ranged() {
			if versions := installedVersionsAdmitted(dep.NameVersion(), opts); len(versions) > 0 {
				return store.Candidate{}, nil, utils.Refuse(ErrNoCandidate, "no installed release satisfies %s. Installed: %s",
					request, strings.Join(versions, ", "))
			}
		}
		return store.Candidate{}, nil, utils.Refuse(ErrNoCandidate, "%s is not installed", declarationOf(request, opts.Type))
	}

	if opts.Type != "" {
		kept, why := ofType(report.Candidates, opts.Type)
		if len(kept) == 0 {
			return store.Candidate{}, nil, utils.Refuse(ErrNoCandidate, "%s", why)
		}
		report.Candidates = kept
	}

	chosen := report.Candidates[0]
	for _, candidate := range report.Candidates {
		if candidate.Layout == store.LayoutFlat {
			chosen = candidate
			break
		}
	}
	var others []store.Candidate
	seen := map[meta.KeyRef]bool{chosen.Identity: true}
	for _, candidate := range report.Candidates {
		if seen[candidate.Identity] {
			continue
		}
		seen[candidate.Identity] = true
		others = append(others, candidate)
	}
	return chosen, others, nil
}

// ofType keeps the candidates whose overlay is of type want, in order. why says why each other one is not, when none is.
//   - The types are read through the disk cache, in one batch.
func ofType(candidates []store.Candidate, want artifact.Type) (kept []store.Candidate, why string) {
	batch := artifactcache.Default().NewBatch()
	defer batch.Flush()
	var others []string
	for _, candidate := range candidates {
		runtime, err := meta.ReadRuntimeWithCache(candidate.Path, batch)
		switch {
		case err != nil:
			others = append(others, fmt.Sprintf("cannot read the type of %s: %v", candidate.Path, err))
		case runtime.Type != want:
			others = append(others, fmt.Sprintf("%s at %s is type=%s, not type=%s", candidate.Name, candidate.Path, runtime.Type, want))
		default:
			kept = append(kept, candidate)
		}
	}
	if len(kept) > 0 {
		return kept, ""
	}
	return nil, strings.Join(others, "; ")
}

// looksLikePath reports whether a target addresses a file rather than an identity.
//   - An identity never contains a separator — `scheme@sha256:<hex>` and a bare digest are both flat — so anything that does is a path, as is anything carrying an image extension.
//   - Routing those here means a .img or .sif is refused for being one rather than for failing to parse as a digest.
func looksLikePath(target string) bool {
	return strings.ContainsRune(target, filepath.Separator) || utils.IsOverlay(target) || utils.IsSif(target)
}

// PinnableFile reports whether Pin takes the file at path as it is.
func PinnableFile(path string) bool {
	_, err := candidateFromPath(path)
	return err == nil
}

// candidateFromPath verifies the .sqf a path request names. A writable .img has
// no identity to pin, so it cannot be one. A symlink is followed.
func candidateFromPath(target string) (store.Candidate, error) {
	if !strings.HasSuffix(target, ".sqf") {
		return store.Candidate{}, utils.Refuse(ErrInvalid, "only .sqf can be pinned, not %s", filepath.Base(target))
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return store.Candidate{}, err
	}
	// Read the file, never scan its directory. A scan applies the flat-name
	// rule — the filename must encode the artifact name — which is right where
	// the filename *is* the address and wrong here: a path pin exists so a
	// project can call the file whatever it likes, and overlays/combined.sqf
	// would be refused for not being testdata--combined--1.0.sqf. This is the
	// same rule project.LookupAt applies when it later resolves the pin,
	// and the two have to agree or a lock could be written and never resolved.
	info, err := os.Stat(absolute)
	if err != nil {
		return store.Candidate{}, utils.Refuse(ErrInvalid, "%s: %w", absolute, err)
	}
	if !info.Mode().IsRegular() {
		return store.Candidate{}, utils.Refuse(ErrInvalid, "%s is not a regular file", absolute)
	}
	artifact, err := compare.Read(absolute)
	if err != nil {
		return store.Candidate{}, utils.Refuse(ErrInvalid, "%s: %w", absolute, err)
	}
	identity, equiv := artifact.IdentityRef(), artifact.EquivRef()
	if identity.Empty() || equiv.Empty() {
		if reason := artifact.Unusable(); reason != "" {
			return store.Candidate{}, utils.Refuse(ErrNoCandidate, "%s carries no verifiable keys:\n%s", absolute, reason)
		}
		return store.Candidate{}, utils.Refuse(ErrNoCandidate, "%s carries no verifiable keys", absolute)
	}
	return store.Candidate{
		Name: artifact.Name, Path: absolute, Root: filepath.Dir(absolute),
		Layout: store.LayoutFlat, Size: info.Size(),
		Identity: identity, Equiv: equiv,
	}, nil
}

// pinnableRequest reports why a pin key cannot be pinned, or "". It says what
// closes the gap, since neither alternative is obvious from the refusal.
func pinnableRequest(request string) string {
	destination, isPath := strings.CutPrefix(request, PathPrefix)
	if !isPath {
		return ""
	}
	if utils.IsImg(destination) {
		return fmt.Sprintf("%s is writable and has no identity to pin; freeze it with `condatainer overlay freeze %s overlays/<name>.sqf` and pin that",
			destination, destination)
	}
	if err := validProjectPath(destination); err != nil {
		return fmt.Sprintf("%v; restore cannot own this path, so copy it under the project and pin that", err)
	}
	return ""
}

// requestName is the artifact name a request addresses, for candidate lookup.
func requestName(request string) (string, error) {
	dep, err := parseRequest(request)
	if err != nil {
		return "", utils.Refuse(ErrInvalid, "%w", err)
	}
	return dep.NameVersion(), nil
}

// vendorClosure writes the pinned artifact and every entry of its embedded capsule into cnt-lock/provenance/.
//   - The capsule is copied, never re-derived, so there is no catalog access and no network.
//   - Entry names come from `capsule.EntryName`, the same as an image's own provenance.
func vendorClosure(root, metaDir string, candidate store.Candidate) (vendored []string, arch string, err error) {
	manifest, err := readStagedManifest(metaDir)
	if err != nil {
		return nil, "", err
	}
	if manifest.Name != candidate.Name {
		return nil, "", fmt.Errorf("%w: %s records the name %s", ErrInvalid, candidate.Path, manifest.Name)
	}
	if manifest.Keys.Identity != candidate.Identity {
		return nil, "", fmt.Errorf("%w: %s records an identity its sources do not derive", ErrInvalid, candidate.Path)
	}
	arch = manifest.Platform.Arch
	if !slices.Contains(pinArchs, arch) {
		return nil, "", fmt.Errorf("%w: %s records the architecture %q", ErrInvalid, candidate.Path, arch)
	}
	// A pin is only as good as its provenance: an artifact built over an
	// unrecorded dependency cannot be rebuilt from the checkout, whatever its
	// own sources say.
	if manifest.ProvenanceComplete != nil && !*manifest.ProvenanceComplete {
		return nil, "", fmt.Errorf("%w: %s was built over a dependency that carried no records",
			ErrInvalid, candidate.Name)
	}

	files, err := stagedFiles(metaDir, capsule.FileNames(manifest))
	if err != nil {
		return nil, "", err
	}
	relative, err := StageEntry(root, capsule.EntryName(manifest.Name, manifest.Keys.Identity.Digest()), files)
	if err != nil {
		return nil, "", err
	}
	vendored = append(vendored, relative)

	capsuleDir := filepath.Join(metaDir, capsule.DirName)
	entries, err := capsule.Entries(capsuleDir)
	if err != nil {
		return nil, "", err
	}
	for _, entry := range entries {
		body, err := stagedFiles(filepath.Join(capsuleDir, entry.Dir), entry.Files)
		if err != nil {
			return nil, "", err
		}
		relative, err := StageEntry(root, entry.Dir, body)
		if err != nil {
			return nil, "", err
		}
		vendored = append(vendored, relative)
	}
	return vendored, arch, nil
}

func readStagedManifest(metaDir string) (meta.Manifest, error) {
	manifest, err := capsule.ReadManifest(metaDir, readBounded)
	if err != nil {
		return meta.Manifest{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if manifest.Keys.Identity.Empty() || manifest.Keys.Equiv.Empty() {
		return meta.Manifest{}, fmt.Errorf("%w: the overlay records no complete keys", ErrInvalid)
	}
	return manifest, nil
}

// stagedFiles reads a fixed file set out of an extracted directory. runtime.json
// is never among them: it is not part of any hashed preimage, so a lock that
// carried it would be carrying something it cannot verify. The name set comes
// from capsule.FileNames, so the lock stages exactly what an image carries.
func stagedFiles(dir string, names []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(names))
	for _, name := range names {
		if name != filepath.Base(name) || name == "." || name == ".." {
			return nil, fmt.Errorf("%w: source file %q is not a plain name", ErrInvalid, name)
		}
		if name == meta.RuntimeFileName {
			continue
		}
		data, err := readBounded(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("%w: cannot read %s: %v", ErrInvalid, name, err)
		}
		out[name] = data
	}
	return out, nil
}

// Apply records a resolved pin and publishes the lock, verifying the whole
// closure first. Publication is last, so a lock is never left pointing at
// something that does not validate.
func Apply(root string, l *Lock, pinned *Pinned) error {
	_, err := apply(root, l, pinned, nil)
	return err
}

// apply is Apply given the verification a previous pin of the same run returned, which a pin extends instead of reading the directory again.
func apply(root string, l *Lock, pinned *Pinned, prior *Verified) (*Verified, error) {
	previous := l.Pins[pinned.Request]
	// The other architectures' artifacts stay only while they are the same
	// artifact name: a re-pin to another one leaves them answering a different
	// request.
	if !sameName(root, previous, pinned.Name) {
		previous.Artifacts = nil
	}
	entry := previous.with(pinned.Arch, pinned.Artifact)
	// Re-pinning never turns a manual pin back into a sweepable one: the artifact
	// changed, not the reason it is in the lock.
	entry.Manual = pinned.Manual || previous.Manual
	return applyWith(root, l, pinned.Request, entry, prior, pinned.Vendored)
}

// sameName reports whether every artifact the pin holds is an artifact called name.
func sameName(root string, pin PinEntry, name string) bool {
	for _, artifact := range pin.Paths() {
		entry, err := ReadEntry(root, artifact)
		if err != nil || entry.Manifest.Name != name {
			return false
		}
	}
	return true
}

// applyEntry writes one entry at key, verifying the whole closure before
// publishing and rolling back to what was there on failure. Apply and the
// reserved-key base pin (DeriveBase, SelectDistro, UseDefaultDistro) both funnel
// through this so neither can publish a lock that does not verify.
func applyEntry(root string, l *Lock, key string, entry PinEntry) error {
	_, err := applyWith(root, l, key, entry, nil, nil)
	return err
}

// applyWith is applyEntry for a pin that wrote the entries at vendored, given the verification of the pin before it.
//   - Only the entries prior does not hold are read.
//   - A problem of another pin that was there before does not refuse this one.
//   - The verification returned is the one for the lock as it stands, including after a refusal.
func applyWith(root string, l *Lock, key string, entry PinEntry, prior *Verified, vendored []string) (*Verified, error) {
	previous, had := l.Pins[key]
	l.Pins[key] = entry

	// An entry the new pin no longer reaches, such as the artifact it replaces, is
	// left for Publish to prune.
	verified, problems := prior.with(root, l, vendored)
	if problems = dropPrunable(problems); len(problems) > 0 {
		if had {
			l.Pins[key] = previous
		} else {
			delete(l.Pins, key)
		}
		without, before := verified.with(root, l, nil)
		own, _ := reach(verified.Entries, entry.Paths())
		problems = slices.DeleteFunc(problems, func(p Problem) bool {
			return p.Request != key && !own[p.Artifact] && slices.Contains(before, p)
		})
		if len(problems) > 0 {
			return without, fmt.Errorf("%w: pinning %s leaves the project invalid:\n  %s",
				ErrInvalid, key, joinProblems(problems))
		}
		l.Pins[key] = entry
	}
	l.AddArch(meta.NativeArch())
	return publish(root, l, verified)
}

// pinBase resolves distro's conventional "<distro>/base" recipe and writes it
// to the reserved BaseKey, replacing whatever was there — there is one root
// per project.
//   - identity picks one installed build. Empty takes the first found, and Others lists the rest.
func pinBase(root string, l *Lock, distro, identity string, manual bool, opts PinOptions) (*Pinned, error) {
	distro = strings.TrimSpace(distro)
	opts = opts.within(root)
	if distro == "" {
		return nil, fmt.Errorf("%w: no distro to pin as this project's root", ErrInvalid)
	}
	pinned, err := Pin(root, distro+"/base", identity, opts)
	if err != nil {
		return nil, err
	}
	if identity == "" {
		if _, rest, err := resolveByName(distro+"/base", opts); err == nil {
			pinned.Others = rest
		}
	}
	previous := l.Pins[BaseKey]
	if !sameName(root, previous, pinned.Name) {
		previous.Artifacts = nil
	}
	entry := previous.with(pinned.Arch, pinned.Artifact)
	entry.Manual = manual
	if err := applyEntry(root, l, BaseKey, entry); err != nil {
		return nil, err
	}
	pinned.Request, pinned.Manual = BaseKey, manual
	return pinned, nil
}

// DeriveBase writes the reserved base pin from distro when the project has none.
//   - An existing base is kept, however it was set, so one machine's default distro never replaces another's choice.
//   - A base with no artifact for this architecture is pinned again under its own distro.
//
// distro is a parameter so this package stays free of machine configuration.
func DeriveBase(root string, l *Lock, distro string, opts PinOptions) (*Pinned, error) {
	existing, ok := l.Pins[BaseKey]
	if !ok {
		return pinBase(root, l, distro, "", false, opts)
	}
	if _, has := existing.For(meta.NativeArch()); has {
		return nil, nil
	}
	if own := BaseDistro(root, existing); own != "" {
		return pinBase(root, l, own, "", existing.Manual, opts)
	}
	return pinBase(root, l, distro, "", existing.Manual, opts)
}

// BaseDistro is the distro a base pin names, or "" when no artifact of it can be read.
//   - It reads the pin's entries until one reads, so it costs one entry and not the lock.
func BaseDistro(root string, pin PinEntry) string {
	for _, artifact := range pin.Paths() {
		if entry, err := ReadEntry(root, artifact); err == nil {
			if distro, _, found := strings.Cut(entry.Manifest.Name, "/"); found {
				return distro
			}
		}
	}
	return ""
}

// CheckDistro is the refusal SelectDistro gives for a base that is not installed. It writes nothing.
func CheckDistro(root, distro, identity string, opts PinOptions) error {
	_, err := resolveCandidate(root, distro+"/base", identity, opts)
	return err
}

// SelectDistro pins distro's "<distro>/base" at the reserved key as a manual choice, at identity when given.
// `project set-distro <distro> [identity]`.
func SelectDistro(root string, l *Lock, distro, identity string, opts PinOptions) (*Pinned, error) {
	return pinBase(root, l, distro, identity, true, opts)
}

// UseDefaultDistro pins distro's base as the derived choice, clearing the manual mark.
// `project set-distro --default`.
func UseDefaultDistro(root string, l *Lock, distro string, opts PinOptions) (*Pinned, error) {
	return pinBase(root, l, distro, "", false, opts)
}

// dropPrunable removes the problems that do not stop a pin being written: an
// entry Publish prunes, and a pin another architecture has yet to answer.
func dropPrunable(problems []Problem) []Problem {
	return slices.DeleteFunc(slices.Clone(problems), func(p Problem) bool {
		return p.Reason == reasonUnreachable || p.Gap
	})
}

func joinProblems(problems []Problem) string {
	out := make([]string, 0, len(problems))
	for _, problem := range problems {
		out = append(out, problem.String())
	}
	return strings.Join(out, "\n  ")
}

// MatchPin finds the pin recorded for request itself, the one that makes its line locked. It never reads the filesystem.
//   - Each of PathCandidates is tried against l.Pins, in order.
//   - Another line's pin never answers, even one a run mounts for this line.
//   - A pin of another type than the request's does not answer. v is what the lock vendors, and may be nil to leave types out.
func MatchPin(l *Lock, v *Verified, request Request) (key string, entry PinEntry, ok bool) {
	for _, candidate := range request.PathCandidates() {
		if entry, ok := l.Pins[candidate]; ok && v.admits(entry, request.Dep.Type) {
			return candidate, entry, true
		}
	}
	return "", PinEntry{}, false
}

// MatchPinFor finds the pin a run mounts for request: its own, else one of another line that the name completes to under distro.
//   - A name completes over the pin keys as module.Complete completes it over what is installed: `r/4.6` finds `ubuntu24/r/4.6.1`.
//   - A name that matches as written is never matched under the distro. A pin whose version is a label is reached only when written in full.
//   - A path matches its own keys alone.
//   - A pin of another type than the request's is passed over. v is what the lock vendors, and may be nil to leave types out.
func MatchPinFor(l *Lock, v *Verified, request Request, distro string) (key string, entry PinEntry, ok bool) {
	if key, entry, ok := MatchPin(l, v, request); ok {
		return key, entry, true
	}
	if request.Kind != KindName || request.Dep.Name == "" {
		return "", PinEntry{}, false
	}
	// keys maps each pinned name/version to its pin key, which is the name/version itself when both exist.
	keys := map[string]string{}
	for key := range l.Pins {
		if dep, err := module.ParseDep(key); err == nil && dep.Version != "" {
			if name := dep.NameVersion(); keys[name] == "" || key == name {
				keys[name] = key
			}
		}
	}
	pins := module.Pool{
		Has: func(d module.Dep) (bool, error) {
			return keys[d.NameVersion()] != "", nil
		},
		Versions: module.HaveFrom(keys),
		Admit: func(name string) (bool, error) {
			pinKey := keys[name]
			if pinKey == "" {
				pinKey = name
			}
			return v.admits(l.Pins[pinKey], request.Dep.Type), nil
		},
	}
	m, found, err := module.Complete(request.Dep, distro, pins)
	if err != nil || !found {
		return "", PinEntry{}, false
	}
	key = keys[m.Name]
	entry, ok = l.Pins[key]
	return key, entry, ok
}

// StalePins lists the pins no script declares any more, sorted.
//   - The reserved base pin and a manual pin are never stale, since a scan cannot speak to whether they belong.
//   - None is when a file could not be read, since it may declare any of them.
func StalePins(l *Lock, result *ScanResult) []string {
	if len(result.Unread()) > 0 {
		return nil
	}
	requested := make(map[string]bool, len(result.Requests))
	for _, request := range result.Requests {
		for _, key := range request.PathCandidates() {
			requested[key] = true
		}
	}
	var stale []string
	for _, key := range l.Requests() {
		if key == BaseKey || l.Pins[key].Manual || requested[key] {
			continue
		}
		stale = append(stale, key)
	}
	sort.Strings(stale)
	return stale
}

// Reconcile rescans a project and drops pins nothing requests any more,
// reporting what remains needPin. It never invents a pin: choosing an
// artifact is an explicit act.
//   - A pin whose records are missing or damaged is kept, for Repair.
func Reconcile(root string, l *Lock, result *ScanResult) (needPin []Request) {
	for _, key := range StalePins(l, result) {
		delete(l.Pins, key)
	}

	verified, _ := Verify(root, l)
	host := meta.NativeArch()
	for _, request := range result.Requests {
		// An unpinnable request is not needPin: there is nowhere for restore
		// to put an answer, and the scanner has already reported it.
		if !request.Kind.Pinnable() {
			continue
		}
		_, pin, ok := MatchPin(l, verified, request)
		if !ok {
			needPin = append(needPin, request)
			continue
		}
		if _, answered := pin.For(host); !answered && !verified.excludes(pin, host) {
			needPin = append(needPin, request)
		}
	}
	return needPin
}

// Repair writes again the records of each pin of this machine that are missing or damaged, from the installed overlay.
//   - It changes no pin. A pin whose build is not here is kept and reported in failed.
//   - repaired are the pins it wrote records for, sorted.
func Repair(root string, l *Lock, opts PinOptions) (repaired []string, failed []error) {
	verified, _ := Verify(root, l)
	if !verified.incomplete {
		return nil, nil
	}
	for _, key := range l.Requests() {
		artifact, ok := l.Pins[key].For(meta.NativeArch())
		if !ok || verified.whole(artifact) {
			continue
		}
		name, identity, _ := strings.Cut(filepath.Base(artifact), "@")
		request, target := key, identity
		switch {
		case strings.HasPrefix(key, PathPrefix):
			target = ""
		case key == BaseKey:
			request = image.DecodeArtifactName(name)
		}
		pinned, err := Pin(root, request, target, opts)
		switch {
		case err == nil && pinned.Artifact == artifact:
			repaired = append(repaired, key)
		case err == nil || errors.Is(err, ErrNoCandidate):
			failed = append(failed, fmt.Errorf(
				"%s: its files in cnt-lock/ are missing or damaged, and the pinned build %s is not installed here", key, identity))
		default:
			failed = append(failed, fmt.Errorf("%s: cannot copy its files into cnt-lock/ again: %w", key, err))
		}
	}
	return repaired, failed
}

// PinAll resolves every request in unpinned and records what it found, so a lock
// says which artifact satisfies each declaration. Each request is applied and
// published on its own: an artifact that is not installed costs one report line,
// and re-running after `create` finishes the job.
func PinAll(root string, l *Lock, needPin []Request, opts PinOptions) (pinned []*Pinned, failed []error) {
	opts = opts.within(root)
	var verified *Verified
	for _, request := range needPin {
		var others []store.Candidate
		if !strings.HasPrefix(request.Key, PathPrefix) {
			// Reported rather than refused: the flat name is what this name
			// resolves to everywhere else, so pinning it is the answer that
			// agrees with the rest of the system.
			typed := opts
			typed.Type = request.Dep.Type
			if _, rest, err := resolveByName(request.Key, typed); err == nil {
				others = rest
			}
		}
		entry, err := pinFirstCandidate(root, request, opts)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		next, err := apply(root, l, entry, verified)
		if next != nil {
			verified = next
		}
		if err != nil {
			failed = append(failed, err)
			continue
		}
		entry.Others = others
		pinned = append(pinned, entry)
	}
	return pinned, failed
}

// pinFirstCandidate tries each of request's PathCandidates against the filesystem and pins the first that answers to a real artifact.
//   - It is the only place resolution checks a file, which is sound because a pinned file must exist.
//   - When the script-relative file wins and the root-relative file exists too, the pin records the root key as Shadowed.
//   - Every other kind has one candidate.
//   - The error returned is that of the first candidate with a file. With no file at any, it says so.
func pinFirstCandidate(root string, request Request, opts PinOptions) (*Pinned, error) {
	opts.Type = request.Dep.Type
	var refused error
	var absent []string
	for i, key := range request.PathCandidates() {
		pinned, err := Pin(root, key, "", opts)
		if err == nil {
			if i == 0 && request.Fallback != "" {
				rel := strings.TrimPrefix(request.Fallback, PathPrefix)
				if _, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); statErr == nil {
					pinned.Shadowed = request.Fallback
				}
			}
			return pinned, nil
		}
		if rel, isPath := strings.CutPrefix(key, PathPrefix); isPath {
			if _, statErr := os.Lstat(filepath.Join(root, filepath.FromSlash(rel))); errors.Is(statErr, fs.ErrNotExist) {
				absent = append(absent, rel)
				continue
			}
		}
		if refused == nil {
			refused = err
		}
	}
	if refused == nil {
		refused = utils.Refuse(ErrNoCandidate, "no file at %s", strings.Join(absent, " or "))
	}
	return nil, refused
}

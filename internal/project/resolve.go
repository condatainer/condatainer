package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
)

// Match is which key a locally available copy has to agree with; a project
// records its own in the lock.
type Match = lock.Match

const (
	MatchEquivalence = lock.MatchEquivalence
	MatchIdentity    = lock.MatchIdentity
)

// LookupFunc finds a local artifact answering to keys under a match mode.
type LookupFunc func(name string, keys meta.Keys, match Match, dirs []string) (store.Candidate, bool)

// LookupAtFunc reports whether the artifact at one exact path satisfies keys.
type LookupAtFunc func(path, name string, keys meta.Keys, match Match) (store.Candidate, bool)

// SearchDirs are where a pinned build of the project at root is looked up: the project's own images directory, then the configured roots.
func SearchDirs(root string) []string {
	return slices.Concat([]string{lock.ImagesPath(root)}, config.GetImageSearchPaths())
}

// LookupLocal finds the locked artifact, or under MatchEquivalence something that can stand in for it.
//   - The exact identity is tried first in both modes, so a caller can report which it got.
//   - Equivalent candidates are interchangeable, so the sorted first is taken for a stable answer.
//   - Candidate keys are read through the disk cache.
func LookupLocal(name string, keys meta.Keys, match Match, dirs []string) (store.Candidate, bool) {
	return lookupIn(store.Scan(store.ScanOptions{Dirs: dirs, Name: name}), name, keys, match)
}

// LookupLocalUncached is LookupLocal reading each candidate's keys from its image, never from the disk cache. A launch uses it.
func LookupLocalUncached(name string, keys meta.Keys, match Match, dirs []string) (store.Candidate, bool) {
	return lookupIn(store.Scan(store.ScanOptions{Dirs: dirs, Name: name, Uncached: true}), name, keys, match)
}

// UnusableNote says why a copy that is here could not be taken, as a clause to add to a "not available" message, or "".
//   - at is the one path a project keeps the artifact at. When empty, the copies of name in dirs are read.
//   - It reads the images again, so it is for the failure alone.
func UnusableNote(name, at string, dirs []string) string {
	var note string
	if at == "" {
		note = store.Scan(store.ScanOptions{Dirs: dirs, Name: name, Uncached: true}).Unusable()
	} else if artifact, err := compare.Read(at); err == nil && artifact.Unusable() != "" {
		note = artifact.Unusable()
	}
	if note == "" {
		return ""
	}
	return "; installed and not usable:\n" + note
}

// lookupIn picks from one scan of name: the exact identity, then under MatchEquivalence an equivalent build.
func lookupIn(report store.Report, name string, keys meta.Keys, match Match) (store.Candidate, bool) {
	exact := store.IdentityQuery{Scheme: keys.Identity.Scheme, SHA256: keys.Identity.SHA256}
	if candidate, err := store.ResolveIdentityIn(name, exact, report); err == nil {
		return candidate, true
	}
	if match.Normalize() == MatchIdentity {
		return store.Candidate{}, false
	}
	equivalent, err := store.EquivalentIn(name,
		store.IdentityQuery{Scheme: keys.Equiv.Scheme, SHA256: keys.Equiv.SHA256}, report)
	if err != nil || len(equivalent.Candidates) == 0 {
		return store.Candidate{}, false
	}
	store.SortReport(&equivalent)
	return equivalent.Candidates[0], true
}

// LookupInput finds a local artifact that may satisfy one dependency edge of a rebuild.
// Unlike LookupLocal it does not ask about a pinned artifact: a build dependency may
// be replaced by whatever leaves the dependent's equivalence key unchanged.
//
//	RoleData     same equivalence key
//	RoleApp      same name/version, any build
//	RoleHistory  any version of that name
//
// The exact recorded identity is preferred, since it gives the dependent its exact
// identity too. Under MatchIdentity nothing else is accepted: a substitution would
// produce a dependent the mode rejects.
func LookupInput(dep meta.Dependency, match Match, dirs []string) (store.Candidate, bool) {
	exact := store.IdentityQuery{Scheme: dep.Identity.Scheme, SHA256: dep.Identity.SHA256}
	if candidate, _, err := store.ResolveIdentity(dep.Name, exact, dirs); err == nil {
		return candidate, true
	}
	if match.Normalize() == MatchIdentity {
		return store.Candidate{}, false
	}

	if dep.Role == meta.RoleData {
		report, err := store.Equivalent(dep.Name,
			store.IdentityQuery{Scheme: dep.Equiv.Scheme, SHA256: dep.Equiv.SHA256}, dirs)
		if err != nil || len(report.Candidates) == 0 {
			return store.Candidate{}, false
		}
		return report.Candidates[0], true
	}

	// Any build of the recorded name/version, which is all an app contributes and
	// is closer to the record than another version would be.
	name := module.Normalize(dep.Name)
	report := store.Scan(store.ScanOptions{Dirs: dirs, Name: name})
	if len(report.Candidates) > 0 {
		return report.Candidates[0], true
	}
	if dep.Role != meta.RoleHistory {
		return store.Candidate{}, false
	}
	return newestOf(toolName(name), dirs)
}

// toolName drops the version component, so "samtools/1.21" matches any samtools.
func toolName(nameVersion string) string {
	parsed, err := module.ParseDep(nameVersion)
	if err != nil {
		return nameVersion
	}
	return parsed.Name
}

// newestOf picks the highest installed version of one tool.
//   - Scan visits the image roots in order, so an earlier root's copy wins a version tie and the nearest one is preferred.
//   - Newest rather than first because any version is correct by the scheme, and the newest is what a person reaching for the tool would expect.
func newestOf(tool string, dirs []string) (store.Candidate, bool) {
	found := map[string]store.Candidate{}
	for _, candidate := range store.Scan(store.ScanOptions{Dirs: dirs}).Candidates {
		if _, nearer := found[candidate.Name]; !nearer {
			found[candidate.Name] = candidate
		}
	}
	version := module.HaveFrom(found).Newest(module.Dep{Name: tool})
	if version == "" {
		return store.Candidate{}, false
	}
	return found[tool+"/"+version], true
}

// Obstacle names what is at a project path when it is neither a file nor nothing, such as "a symlink", else "".
//   - A restore never replaces one.
func Obstacle(path string) string {
	info, err := os.Lstat(path)
	switch {
	case err != nil || info.Mode().IsRegular():
		return ""
	case info.Mode()&os.ModeSymlink != 0 && !utils.FileExists(path):
		return "a broken symlink"
	case info.Mode()&os.ModeSymlink != 0:
		return "a symlink"
	case info.IsDir():
		return "a folder"
	}
	return "a special file"
}

// LookupAt reports whether the artifact a project path declares is there and
// satisfies the match mode.
//
//   - The path is the whole lookup. The artifact is project-owned, so a copy in an images root is not a substitute.
//   - A symlink is followed, since the keys are read from the overlay itself.
//   - The filename is an address, never a name: the name comes from the script's #TARGET:, so decoding the filename would reject valid artifacts.
func LookupAt(path, name string, keys meta.Keys, match Match) (store.Candidate, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return store.Candidate{}, false
	}
	artifact, err := compare.Read(path)
	if err != nil || artifact.Name != name {
		return store.Candidate{}, false
	}
	candidate := store.Candidate{
		Name: artifact.Name, Path: path, Root: filepath.Dir(path),
		Layout: store.LayoutFlat, Size: info.Size(),
		Identity: artifact.IdentityRef(), Equiv: artifact.EquivRef(),
	}
	if candidate.Identity == keys.Identity {
		return candidate, true
	}
	if match.Normalize() == MatchEquivalence && candidate.Equiv == keys.Equiv {
		return candidate, true
	}
	return store.Candidate{}, false
}

// Mount is one declaration resolved to something the runtime can mount.
type Mount struct {
	// Request is the pin key this answers.
	Request string
	// Name is the artifact name, empty for an unpinnable declaration.
	Name string
	// Path is absolute. Inside a project a relative declaration is relative to
	// the project root, and the runtime resolves a relative overlay against the
	// process working directory — which a scheduler chooses. Resolving here is
	// what keeps the two from disagreeing.
	Path string
	// Identity is what the lock records; Found is what is actually there, set
	// only when an equivalent artifact stands in.
	Identity string
	Found    string
	// Unpinned marks a declaration no pin can answer, mounted as the literal
	// path it names.
	Unpinned bool
	// Live marks a name no pin answered, mounted from a live catalog/disk
	// resolve instead — only ever set when ResolveOptions.LiveResolve asked
	// for that fallback. Identity is empty: nothing was pinned, so there is
	// nothing recorded to compare against.
	Live bool
	// Borrowed marks a mount of a pin recorded for another line. The line has no pin of its own.
	Borrowed bool
	// Written is the request's, set for a file a run declares.
	Written string
	// Type is the request's type=.
	Type artifact.Type
}

// Declaration is the request this answers as its line writes it: Request, and type= when it has one.
func (m Mount) Declaration() string { return declaration(m.Request, m.Type) }

func declaration(request string, typ artifact.Type) string {
	if typ == "" {
		return request
	}
	return request + " type=" + string(typ)
}

// Unrecorded reports that value, the overlay a slot was bound to, has no pin: the mount is live, is a file with no pin, or borrows the pin of another name.
func (m Mount) Unrecorded(value string) bool {
	return m.Live || m.Unpinned || m.Borrowed && m.Name != module.Normalize(value)
}

// Unresolved is one declaration that cannot be mounted, and why.
type Unresolved struct {
	Request string
	Reason  string
	// Missing is set when nothing for the request is here, as against something that is here and cannot be used.
	Missing bool
	// Note is what a list of missing overlays writes after one: how it is pinned, or that it is not.
	Note string
	// Unusable is why copies that are here could not be taken, empty when there are none.
	Unusable string
	// Slot is the #SLOT: the overlay is for, set by a caller that binds slots.
	Slot string
	// Pin is the lock key that answers the request, empty when none does.
	Pin string
	// Restorable is set when `project restore` can supply it: it is pinned, and no copy is here.
	Restorable bool
	// Unrestorable is set when it is pinned and no restore can supply it: a snapshot the lock records no registry for.
	Unrestorable bool
	// Changed is the root-relative file that is there and is not what its pin records.
	Changed string
	// Obstructed is set when what is there is not a file, which `project restore` does not replace.
	Obstructed bool
	// Pinnable is set when `project pin` takes the changed file.
	Pinnable bool
	// Type is the request's type=.
	Type artifact.Type
}

// Declaration is the request as its line writes it: Request, and type= when it has one.
func (u Unresolved) Declaration() string { return declaration(u.Request, u.Type) }

// Shown is the request as a message names it: a file by its path, and with the slot it is for.
func (u Unresolved) Shown() string {
	shown := strings.TrimPrefix(u.Declaration(), lock.PathPrefix)
	if u.Slot != "" {
		shown += " (slot " + u.Slot + ")"
	}
	return shown
}

// Resolution is everything one script's declarations resolve to.
type Resolution struct {
	Root   string
	Mounts []Mount
	// Unresolved is non-empty when the project cannot run as locked.
	Unresolved []Unresolved
	// verified is what the lock vendors, as read for this resolution.
	verified *lock.Verified
}

// Complete reports whether every declaration resolved.
func (r *Resolution) Complete() bool { return len(r.Unresolved) == 0 }

// Refusal is why the project cannot run as locked, or nil when every declaration resolved.
func (r *Resolution) Refusal() error {
	return RefusalOf(r.Root, r.Unresolved)
}

// ResolveOptions tunes resolution.
type ResolveOptions struct {
	// Match is which key a local copy must agree with. Empty means the lock's.
	Match Match
	// SearchDirs overrides the image roots. Without it a pinned build is looked up in SearchDirs of the project, and a live resolve in the configured roots.
	SearchDirs []string
	// LiveResolve mounts what is here for a request no pin answers, as outside a
	// project: a name by what is installed, and a file that exists. A file that
	// does not exist is then unresolved. A caller resolving a fixed requirement,
	// such as the project's base, leaves it unset and keeps the refusal.
	LiveResolve bool
	// Distro is what SolveName retries a bare or partial name under when
	// LiveResolve is set — the project's selected root, or the configured
	// default. Supplied rather than derived, matching SolveName's own rule
	// that have and distro are always given, never looked up internally.
	Distro string
	// Uncached makes a name resolve by reading each candidate's keys from its image,
	// never from the disk cache. A launch sets it. A scan leaves it off.
	Uncached bool
	// lookup and lookupAt are injected for tests.
	lookup   LookupFunc
	lookupAt LookupAtFunc
}

func (o ResolveOptions) resolver() LookupFunc {
	if o.lookup != nil {
		return o.lookup
	}
	if o.Uncached {
		return LookupLocalUncached
	}
	return LookupLocal
}

func (o ResolveOptions) pathResolver() LookupAtFunc {
	if o.lookupAt != nil {
		return o.lookupAt
	}
	return LookupAt
}

// Resolve turns one script's declarations into absolute paths to mount, using the
// project's lock and, for a name no pin answers, optionally a live resolve.
//
//   - It is the one entry point execution and restore share, so they cannot disagree about a lock.
//   - It acquires nothing. An absent artifact is reported unresolved, never fetched or built.
//   - A request no pin answers is unresolved, unless opts.LiveResolve is set and what it names is here.
func Resolve(ctx context.Context, root string, l *lock.Lock, requests []lock.Request, opts ResolveOptions) (*Resolution, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	verified, problems := lock.Verify(root, l)
	if problems = lock.WithoutGaps(problems); len(problems) > 0 {
		resolution := &Resolution{Root: root, verified: verified}
		for _, problem := range problems {
			resolution.Unresolved = append(resolution.Unresolved,
				Unresolved{Request: problem.Request, Reason: problem.Reason})
		}
		return resolution, nil
	}

	match := opts.Match
	if match == "" {
		match = l.Match
	}
	match = match.Normalize()
	resolve, resolveAt := opts.resolver(), opts.pathResolver()
	pinDirs := opts.SearchDirs
	if pinDirs == nil {
		pinDirs = SearchDirs(root)
	}
	resolution := &Resolution{Root: root, verified: verified}
	host := meta.NativeArch()

	for _, request := range requests {
		mounted := func(m Mount) {
			m.Type = request.Dep.Type
			resolution.Mounts = append(resolution.Mounts, m)
		}
		refused := func(u Unresolved) {
			u.Type = request.Dep.Type
			resolution.Unresolved = append(resolution.Unresolved, u)
		}
		// An unpinnable declaration is mounted as written: there is nowhere for
		// a pin to point, and the scanner has already reported it as a finding.
		if !request.Kind.Pinnable() {
			at := literalPath(root, request)
			if err := utils.CheckFile(at); err != nil && opts.LiveResolve {
				refused(Unresolved{Request: request.Key, Reason: err.Error(), Missing: errors.Is(err, utils.ErrFileNotFound)})
			} else {
				mounted(Mount{
					Request: request.Key, Written: request.Written, Path: at, Unpinned: true,
				})
			}
			continue
		}
		matchedKey, pin, ok := lock.MatchPinFor(l, verified, request, opts.Distro)
		if !ok {
			if request.Kind == lock.KindName && opts.LiveResolve {
				mount, resolved, err := resolveLive(ctx, opts, request)
				if err != nil {
					return nil, err
				}
				if resolved {
					mounted(mount)
					continue
				}
			}
			missing, note := false, ""
			reason := "not pinned"
			if request.Kind == lock.KindName && opts.LiveResolve {
				missing, note = true, "not pinned"
				if _, _, other := lock.MatchPinFor(l, nil, request, opts.Distro); other {
					note = fmt.Sprintf("the pin is not type=%s", request.Dep.Type)
				}
				reason = "not installed, " + note
			}
			if request.Kind == lock.KindPath && opts.LiveResolve {
				at := literalPath(root, request)
				err := utils.CheckFile(at)
				if err == nil {
					mounted(Mount{
						Request: request.Key, Written: request.Written, Path: at, Unpinned: true,
					})
					continue
				}
				missing, reason = errors.Is(err, utils.ErrFileNotFound), err.Error()
			}
			refused(Unresolved{Request: request.Key, Reason: reason, Missing: missing, Note: note})
			continue
		}
		artifact, ok := pin.For(host)
		if !ok {
			refused(Unresolved{Request: request.Key, Pin: matchedKey,
				Reason: fmt.Sprintf("the pin has no %s artifact; run `condatainer project lock` on this machine", host)})
			continue
		}
		entry, ok := verified.Entries[artifact]
		if !ok {
			refused(Unresolved{Request: request.Key, Pin: matchedKey,
				Reason: "the pinned overlay is not vendored"})
			continue
		}
		keys := meta.Keys{Identity: entry.Identity, Equiv: entry.Equiv}
		// A snapshot cannot be rebuilt, so a recorded registry is its only source.
		unrestorable := key.IsSnapshot(entry.Manifest) && len(l.Remotes[artifact]) == 0
		mount := Mount{Request: request.Key, Written: request.Written, Name: entry.Manifest.Name, Identity: entry.Identity.Digest(),
			Borrowed: !slices.Contains(request.PathCandidates(), matchedKey)}

		var candidate store.Candidate
		var at string
		if request.Kind == lock.KindPath {
			// matchedKey, not request.Path: a fallback candidate answers under
			// a different suffix than the one as scanned, and that is where
			// restore actually placed the file.
			suffix := strings.TrimPrefix(matchedKey, lock.PathPrefix)
			at = filepath.Join(root, filepath.FromSlash(suffix))
			candidate, ok = resolveAt(at, entry.Manifest.Name, keys, match)
		} else {
			candidate, ok = resolve(entry.Manifest.Name, keys, match, pinDirs)
		}
		if !ok && request.Kind == lock.KindPath {
			if there := Obstacle(at); there != "" && !utils.FileExists(at) {
				refused(Unresolved{Request: request.Key, Pin: matchedKey, Obstructed: true,
					Changed: strings.TrimPrefix(matchedKey, lock.PathPrefix), Unrestorable: unrestorable,
					Reason: there + " is there, not the pinned file"})
				continue
			}
		}
		if !ok && request.Kind == lock.KindPath && utils.FileExists(at) {
			refused(Unresolved{Request: request.Key, Pin: matchedKey,
				Changed: strings.TrimPrefix(matchedKey, lock.PathPrefix), Unrestorable: unrestorable,
				Obstructed: Obstacle(at) != "",
				Pinnable:   lock.PinnableFile(at),
				Reason: fmt.Sprintf("the file differs from the pinned %s at %s",
					entry.Manifest.Name, short(entry.Identity.Digest())) +
					UnusableNote(entry.Manifest.Name, at, pinDirs)})
			continue
		}
		if !ok {
			note := "pinned at " + short(entry.Identity.Digest())
			if request.Kind == lock.KindName && request.Key != entry.Manifest.Name {
				note = "pinned at " + entry.Manifest.Name + "@" + short(entry.Identity.Digest())
			}
			if match == MatchIdentity {
				note += ", no other build accepted"
			}
			if unrestorable {
				note += ", cannot be restored: no registry recorded"
			}
			absent := "not installed, "
			if request.Kind == lock.KindPath {
				absent = "not found, "
			}
			unusable := UnusableNote(entry.Manifest.Name, at, pinDirs)
			refused(Unresolved{Request: request.Key, Pin: matchedKey, Missing: true, Note: note, Unusable: unusable,
				Restorable: !unrestorable, Unrestorable: unrestorable,
				Reason: absent + note + unusable})
			continue
		}
		mount.Path = candidate.Path
		if candidate.Identity != entry.Identity {
			mount.Found = candidate.Identity.Digest()
		}
		mounted(mount)
	}
	return resolution, nil
}

// ResolveUnlocked resolves declarations for a caller standing outside any
// project: there is no lock, so a name resolves live exactly as it does inside
// one when no pin answers it (installed first, never a build), and a path is
// its own answer. It returns one Mount per request, in request order; a name
// nothing installed answers has an empty Path, for the caller to report.
func ResolveUnlocked(ctx context.Context, requests []lock.Request, opts ResolveOptions) ([]Mount, error) {
	mounts := make([]Mount, 0, len(requests))
	for _, request := range requests {
		if request.Kind != lock.KindName {
			mounts = append(mounts, Mount{Request: request.Key, Path: request.Path, Unpinned: true})
			continue
		}
		mount, resolved, err := resolveLive(ctx, opts, request)
		if err != nil {
			return nil, err
		}
		if !resolved {
			mount = Mount{Request: request.Key, Type: request.Dep.Type}
		}
		mounts = append(mounts, mount)
	}
	return mounts, nil
}

// ResolveInstalled resolves each of names, written as a #DEP: writes it, for a caller outside any project, and builds nothing.
//   - It returns one Mount per name, in order. A name nothing installed answers has an empty Path.
//   - A file is made absolute when it exists, and is unanswered when it does not.
func ResolveInstalled(ctx context.Context, names []string, distro string) ([]Mount, error) {
	requests := make([]lock.Request, len(names))
	for i, name := range names {
		request, reason := lock.ParseDeclaration(name)
		if reason != "" {
			return nil, fmt.Errorf("%s: %s", name, reason)
		}
		requests[i] = request
	}
	mounts, err := ResolveUnlocked(ctx, requests, ResolveOptions{Distro: distro})
	if err != nil {
		return nil, err
	}
	for i, request := range requests {
		if request.Kind == lock.KindName {
			continue
		}
		mounts[i].Path = ""
		if abs, err := filepath.Abs(names[i]); err == nil && utils.FileExists(abs) {
			mounts[i].Path = abs
		}
	}
	return mounts, nil
}

// resolveLive answers a KindName request no pin matched, by what is installed, as module.Complete completes the name.
//   - An installed name written in full is taken as written when its range admits it.
//   - With type=, a name is taken only when a copy of it is that type, and the first such copy is mounted. A copy whose type cannot be read is warned about.
//   - found is false, with no error, when nothing installed answers. It reads no recipe and builds nothing.
func resolveLive(ctx context.Context, opts ResolveOptions, request lock.Request) (Mount, bool, error) {
	scan, err := image.ScanOverlays(image.ScanOptions{Dirs: opts.SearchDirs})
	if err != nil {
		return Mount{}, false, err
	}
	installed := module.Pool{
		Has: func(d module.Dep) (bool, error) {
			return len(scan[d.NameVersion()]) > 0, nil
		},
		Versions: module.HaveFrom(scan),
	}
	// typed holds, for a name taken by its type, the copy that passed.
	typed := map[string]string{}
	if want := request.Dep.Type; want != "" {
		installed.Admit = func(name string) (bool, error) {
			for _, path := range scan[name] {
				runtime, err := meta.ReadRuntime(path)
				if err != nil {
					logging.FromContext(ctx).Warn(fmt.Sprintf("cannot read the type of %s: %v", path, err))
					continue
				}
				if runtime.Type == want {
					typed[name] = path
					return true, nil
				}
			}
			return false, nil
		}
	}
	m, found, err := module.Complete(request.Dep, opts.Distro, installed)
	if err != nil || !found || len(scan[m.Name]) == 0 {
		return Mount{}, false, err
	}
	path := scan[m.Name][0]
	if request.Dep.Type != "" {
		path = typed[m.Name]
	}
	return Mount{Request: request.Key, Name: m.Name, Path: path, Live: true, Type: request.Dep.Type}, true, nil
}

// literalPath is where an unpinnable declaration points. A project-relative one
// is anchored on the root like every other path in a project; an external one
// already says where it is.
func literalPath(root string, request lock.Request) string {
	if filepath.IsAbs(request.Path) {
		return request.Path
	}
	return filepath.Join(root, filepath.FromSlash(request.Path))
}

// short is the first 12 digits of a digest, as every list of overlays writes an identity.
func short(digest string) string {
	digest = strings.TrimPrefix(digest, "sha256:")
	return digest[:min(len(digest), 12)]
}

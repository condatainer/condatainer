// Package restore makes a project's locked identities locally available.
//
// Planning is separated from acquisition on purpose. A plan is computed from
// the checkout and what is already installed, writes nothing, contacts nothing,
// and acquires no lock — so `--dry-run` can print exactly what would happen
// before anything expensive or irreversible starts.
package restore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
)

// Match is which of an artifact's two keys a restored copy has to agree with.
// Defined by internal/project so restore and project-aware execution cannot
// disagree about what a lock means.
type Match = project.Match

const (
	// MatchEquivalence accepts anything that can substitute for what was locked.
	MatchEquivalence = project.MatchEquivalence
	// MatchIdentity accepts only the exact build the lock names.
	MatchIdentity = project.MatchIdentity
)

// Action is how one artifact will be made available.
type Action string

const (
	// ActionAdopt reuses a verified artifact that is already here.
	ActionAdopt Action = "adopt"
	// ActionFetch downloads a recorded registry remote.
	ActionFetch Action = "fetch"
	// ActionBuild rebuilds from the vendored sources.
	ActionBuild Action = "build"
	// ActionCopy copies the artifact its name pin provides to a project path.
	ActionCopy Action = "copy"
	// ActionUnavailable is an artifact that is neither here nor obtainable. A
	// plan carrying one is never complete.
	ActionUnavailable Action = "unavailable"
)

// Step is one artifact's place in a restore.
type Step struct {
	// Artifact is the vendored directory, relative to the lock directory.
	Artifact string
	Name     string
	// Identity is what the lock records.
	Identity meta.KeyRef
	// Found is the identity actually present, set only when an equivalent
	// artifact stands in for the locked one. Empty for an exact hit, so a reader
	// can tell a substitution from a match without comparing two digests.
	Found  meta.KeyRef
	Action Action
	// Direct reports that a pin mounts this artifact. A closure-only step
	// is a build dependency, materialized only because something above it must be
	// rebuilt.
	Direct bool
	// Requests are the pin keys this artifact answers, sorted. Empty for
	// a closure-only step.
	Requests []string
	// Destination is the project-relative path this artifact must end up at,
	// set only for a `path:` pin. Empty means the artifact is addressed
	// by identity and goes wherever the store's destination rule puts it.
	//
	// A project path is an output, not somewhere to look: a step carrying one
	// is never satisfied by, and never installed into, a shared images root.
	Destination string
	// Replaces describes a different artifact already sitting at Destination
	// that this step will overwrite — its identity, "an unreadable file" when
	// the bytes there are not a readable artifact, or "a file with no verifiable
	// keys". Empty when the path is free or holds something that answers the lock.
	//
	// A restore renames over that file, so a plan that did not say this would
	// preview an overwrite as an ordinary build.
	Replaces string
	// Path and Layout are set when the artifact was found locally. For a
	// destination step Path is that destination, already present and verified.
	Path   string
	Layout store.Layout
	// Remotes are the recorded fetch locations, in retry order.
	Remotes []lock.Remote
	// DependsOn are the artifacts that must exist first, sorted.
	DependsOn []string
	// RequiresInput reports that a rebuild would prompt, for asked #INPUT: answers that no --input gives.
	RequiresInput bool
	// Inputs are the inputs this artifact declares that --input names, in declaration order.
	Inputs []string
	// declared are the names of every input the artifact's recipe declares. Read only when --input is given.
	declared []string
	// Arch is the artifact's recorded architecture, or "noarch".
	Arch string
	// StoreOnly keeps this step out of the bare name because a pin in the
	// same plan answers to it. Set only on a build dependency being installed.
	StoreOnly bool
	// Unbuildable reports an artifact with no sources to rebuild from, so a
	// registry copy is the only thing that can produce it.
	Unbuildable bool
	// Problems are why this step cannot be attempted, empty for one that can. None names the step.
	Problems []string
	// Cause is the skipped artifact beneath this rebuild, which is why it is not attempted. Empty otherwise.
	Cause string
	// Root is the artifact of the project's root that this rebuild runs over, empty for one that runs over none.
	Root string
	// InJob reports a rebuild that a scheduler job runs, and Queued one whose job is already waited on. MarkJobs sets both.
	InJob, Queued bool
	// InProject reports a new build installed into the project, not into the layer of Options.ImagesDir.
	InProject bool
}

// Label is what the step is called in a plan: its project path, else its name.
func (s Step) Label() string {
	if s.Destination != "" {
		return s.Destination
	}
	return s.Name
}

// Skipped reports that the restore leaves this step out, for its own problem or for one beneath it.
func (s Step) Skipped() bool { return len(s.Problems) > 0 || s.Cause != "" }

// needs is the artifacts that must be available before this step can be rebuilt or copied.
func (s Step) needs() []string {
	if s.Action == ActionCopy {
		return []string{s.Artifact}
	}
	if s.Root == "" {
		return s.DependsOn
	}
	return append(slices.Clone(s.DependsOn), s.Root)
}

// verdict is how a step's result relates to the lock, decided by whether an
// equivalent artifact stood in for the locked identity.
func (s Step) verdict() compare.Verdict {
	if !s.Found.Empty() {
		return compare.Equivalent
	}
	return compare.Exact
}

// Plan is a dependency-first restore, with everything that would prevent it.
type Plan struct {
	Root  string
	Match Match
	// Base is the artifact path of the project's root pin, empty when it has none.
	Base string
	// Steps are ordered so every step's DependsOn precede it.
	Steps []Step
	// Problems belong to no one step, and stop the whole restore.
	Problems []string

	// verified is what Compute read the lock against, for the marking and the report of this plan.
	verified *lock.Verified
}

// Verified is the verification of the lock this plan was computed from, with no entries for a plan not computed.
func (p *Plan) Verified() *lock.Verified {
	if p.verified == nil {
		return &lock.Verified{Entries: map[string]*lock.Entry{}}
	}
	return p.verified
}

// Runnable reports whether the restore can start. A skipped step does not stop it.
func (p *Plan) Runnable() bool { return len(p.Problems) == 0 }

// Complete reports whether the restore can make every pin available.
func (p *Plan) Complete() bool {
	return p.Runnable() && !slices.ContainsFunc(p.Steps, Step.Skipped)
}

// AllProblems is the problems of the plan and then of its steps, each once. A step's follows its label.
func (p *Plan) AllProblems() []string {
	out := slices.Clone(p.Problems)
	for _, step := range p.Steps {
		for _, problem := range step.Problems {
			if line := step.Label() + ": " + problem; !slices.Contains(out, line) {
				out = append(out, line)
			}
		}
	}
	return out
}

// Work reports how many steps would acquire something. A plan of nothing but
// adoptions is already satisfied.
func (p *Plan) Work() int {
	var n int
	for _, step := range p.Steps {
		if step.Action != ActionAdopt && !step.Skipped() {
			n++
		}
	}
	return n
}

// Options tunes planning.
type Options struct {
	// Wait waits for another run that holds where a step publishes, where a restore otherwise fails that step.
	Wait bool
	// Match is which key a local copy has to agree with. Empty means the lock's.
	Match Match
	// Verified is a verification of the lock the caller already holds, which saves reading the directory again. Nil reads it.
	Verified *lock.Verified
	// SkipPrebuilt ignores every recorded remote and plans a local build
	// instead. It is not a claim that the machine is offline: a build needs the
	// network too, and generally more of it — a Conda replay downloads every
	// pinned package URL, a recipe fetches its own sources, and resolving an
	// absent base bootstraps one from a registry. On a compute node without
	// egress the answer is the proxy (internal/runtime/proxy), not this flag.
	SkipPrebuilt bool
	// KeepBuildDeps installs a newly produced build dependency through the ordinary
	// destination rule instead of discarding it with the restore. An input that
	// was already installed is adopted in place either way.
	KeepBuildDeps bool
	// Replace allows a project path holding something that does not answer the
	// lock to be overwritten. Without it the step is skipped.
	//
	// A project path is the only place a restore can destroy a file: an artifact
	// addressed by name goes wherever the store's destination rule puts it, which
	// never takes a name another identity already holds.
	Replace bool
	// Usage asks for the usage line, and a submitted rebuild repeats it.
	Usage bool
	// Layer is the data layer that ImagesDir belongs to, when the user chose one. A submitted rebuild repeats it.
	//   - With none, a build whose plain name is taken goes to the project, if it can be written.
	Layer config.DataLayer
	// ImagesDir is where a new named overlay is installed. Empty means the first writable one.
	ImagesDir string
	// SearchDirs overrides the configured image roots.
	SearchDirs []string
	// HostArch is the architecture to plan for. Empty means this machine.
	HostArch string
	// SubmitJobs allows a rebuild carrying scheduler directives to be handed to
	// the scheduler instead of run here. Ignored inside a job, which is already
	// the machine the work was sent to.
	SubmitJobs bool
	// Pins narrows the restore to what these lock keys name, with their closures and the root. Empty keeps every pin.
	Pins []string
	// Only narrows the restore to one vendored artifact and its closure. A
	// submitted job carries it so the job produces exactly what it was sent for
	// and leaves every other artifact to whoever asked for that one.
	Only string
	// Inputs are the sources named with --input. A rebuild takes each for the input of that name, asked or not.
	Inputs []build.InputOverride
	// Answers are the answers to a recipe's prompts per artifact path, one per
	// asked #INPUT: in declaration order. They are never recorded.
	Answers map[string][]string
	// Ask puts the prompts of one rebuild and returns the answers. Nil when there is no one to ask and nothing piped.
	//   - Run calls it for every rebuild before it acquires anything. Compute never does.
	Ask func(ctx context.Context, name string, prompts []string) ([]string, error)
	// Show prints the plan a run follows. Run calls it once, before its first question or step, and Compute never does.
	Show func(*Plan)
	// shown reports that Show has run.
	shown bool
	// unanswered is why a rebuild's questions got no usable answer, per artifact path.
	unanswered map[string]string
	// askable plans a rebuild that asks as if there were someone to ask.
	askable bool
	// What Run learns of the rebuilds another producer holds, keyed by stepKey.
	//   - queued are waited on as jobs, and busy are skipped, with why.
	//   - waived ask nothing here: those, and the build dependencies only they would use.
	queued, waived map[string]bool
	busy           map[string]string
	// lookup finds a local copy of one locked artifact. Injected for tests.
	lookup lookupFunc
	// lookupAt finds the artifact at one exact path. Injected for tests.
	lookupAt lookupAtFunc
	// lookupInput finds something that may satisfy one dependency edge.
	// Injected for tests.
	lookupInput lookupInputFunc
}

// lookupFunc finds a local artifact answering to keys under a match mode.
type lookupFunc = project.LookupFunc

// lookupAtFunc reports whether the artifact at one exact path satisfies keys.
type lookupAtFunc = project.LookupAtFunc

// lookupInputFunc finds a local artifact that may satisfy one dependency edge.
type lookupInputFunc func(dep meta.Dependency, match Match, dirs []string) (store.Candidate, bool)

// storeOptions is where the build step provides goes for the project at root.
func (o Options) storeOptions(root string, step Step, equiv meta.KeyRef) store.BeginOptions {
	return store.BeginOptions{ImagesDir: o.ImagesDir, Equiv: equiv, StoreOnly: step.StoreOnly,
		ProjectDir: lock.ImagesPath(root), TakenToProject: o.takenToProject(root)}
}

// takenToProject reports whether a build whose plain name is taken goes to the project at root.
func (o Options) takenToProject(root string) bool {
	return o.Layer == "" && utils.CanWriteToExistingAncestor(filepath.Join(lock.ImagesPath(root), store.DirName))
}

// markProject records on steps which new builds are installed into the project.
func markProject(root string, steps []Step, opts Options) {
	project := lock.ImagesPath(root)
	names := opts.SearchDirs
	if names == nil {
		names = config.GetImageSearchPaths()
	}
	if opts.ImagesDir != "" {
		names = append([]string{opts.ImagesDir}, names...)
	}
	names = slices.DeleteFunc(slices.Clone(names), func(dir string) bool { return dir == project })
	taken := opts.takenToProject(root)
	for i, step := range steps {
		installs := step.Action == ActionBuild || step.Action == ActionFetch
		if !installs || step.Skipped() || step.Destination != "" || isTransient(step, opts) {
			continue
		}
		steps[i].InProject = opts.Layer == config.LayerProject ||
			taken && (step.StoreOnly || store.NameTaken(step.Name, names))
	}
}

func (o Options) resolver() lookupFunc {
	if o.lookup != nil {
		return o.lookup
	}
	return project.LookupLocal
}

func (o Options) pathResolver() lookupAtFunc {
	if o.lookupAt != nil {
		return o.lookupAt
	}
	return project.LookupAt
}

func (o Options) inputResolver() lookupInputFunc {
	if o.lookupInput != nil {
		return o.lookupInput
	}
	if o.lookup != nil {
		// A caller that injected only a name lookup answers for build dependencies the
		// same way, so it can never fall through to the real image roots.
		return func(dep meta.Dependency, match Match, dirs []string) (store.Candidate, bool) {
			return o.lookup(dep.Name, meta.Keys{Identity: dep.Identity, Equiv: dep.Equiv}, match, dirs)
		}
	}
	return project.LookupInput
}

// verify is the lock's verification: the one Verified holds, checked against the lock as it stands, else a read of the directory.
func (o Options) verify(root string, l *lock.Lock) (*lock.Verified, []lock.Problem) {
	if o.Verified != nil {
		return o.Verified.Recheck(root, l)
	}
	return lock.Verify(root, l)
}

// Compute plans a restore from a verified lock.
//   - It runs the checkout-local validation `project validate --lock-only` does, and stops when the lock is not sound.
//   - Nothing here writes, fetches or locks.
//   - An artifact already present is adopted, and only a genuine miss becomes a fetch or a rebuild.
func Compute(root string, l *lock.Lock, opts Options) *Plan {
	match := opts.Match
	if match == "" {
		match = l.Match
	}
	match = match.Normalize()
	plan := &Plan{Root: root, Match: match}

	verified, problems := opts.verify(root, l)
	plan.verified = verified
	if problems = lock.WithoutGaps(problems); len(problems) > 0 {
		for _, problem := range problems {
			plan.Problems = append(plan.Problems, problem.String())
		}
		return plan
	}

	hostArch := opts.HostArch
	if hostArch == "" {
		hostArch = meta.NativeArch()
	}
	// Only this machine's artifacts are planned; another architecture's stay
	// vendored and unreached.
	selection := verified.Select(l, hostArch)
	for _, gap := range selection.Gaps {
		plan.Problems = append(plan.Problems, gap.String())
	}
	verified = verified.Scope(selection)
	plan.Base = selection.Artifacts[lock.BaseKey]
	resolve, resolveAt, resolveInput := opts.resolver(), opts.pathResolver(), opts.inputResolver()
	lookIn := opts.SearchDirs
	if lookIn == nil {
		lookIn = lock.SearchDirs(root)
	}

	// How each artifact is depended on, which decides what may stand in for it
	// when it is only a build dependency.
	edges := inboundEdges(verified)

	named, destinations := split(selection)

	order, cycle := topological(verified)
	if cycle != "" {
		plan.Problems = append(plan.Problems, cycle)
		return plan
	}

	// A closure-only step may be pruned below, and its problems with it.
	var steps []Step

	for _, artifact := range order {
		entry := verified.Entries[artifact]
		base := Step{
			Artifact: artifact,
			Name:     entry.Manifest.Name,
			Identity: entry.Identity,
			Remotes:  l.Remotes[artifact],
			Arch:     entry.Manifest.Platform.Arch,

			RequiresInput: entry.Manifest.Source.RequiresInput,
			Unbuildable:   key.IsSnapshot(entry.Manifest),
			DependsOn:     dependsOn(verified, entry),
		}
		base = withInputs(base, entry, opts.Inputs)
		keys := meta.Keys{Identity: entry.Identity, Equiv: entry.Equiv}

		placements := destinations[artifact]
		byName := len(named[artifact]) > 0
		// What the name pin provides, for the paths that pin the same artifact.
		var source Step
		if byName || len(placements) == 0 {
			step := base
			step.Direct = byName
			step.Requests = sorted(named[artifact])
			// A pin has to answer for its own keys — someone asked for it by
			// name. A build dependency only has to leave its dependent's equivalence
			// unchanged, which is what its edge's role states.
			find := func() (store.Candidate, bool) {
				if step.Direct {
					return resolve(entry.Manifest.Name, keys, match, lookIn)
				}
				dep, ok := edges[artifact]
				if !ok {
					return resolve(entry.Manifest.Name, keys, match, lookIn)
				}
				return resolveInput(dep, match, lookIn)
			}
			source = asRebuild(classify(step, keys, hostArch, opts, find), entry, plan.Base)
			steps = append(steps, source)
		}

		// One step per project destination: two paths selecting one artifact are
		// two files to produce, not one artifact to place twice.
		for _, destination := range sortedKeys(placements) {
			step := base
			step.Direct, step.Destination = true, destination
			step.Requests = sorted(placements[destination])
			at := filepath.Join(root, filepath.FromSlash(destination))
			step = classify(step, keys, hostArch, opts, func() (store.Candidate, bool) {
				return resolveAt(at, entry.Manifest.Name, keys, match)
			})
			if step.Action != ActionAdopt {
				if byName {
					step = asCopy(step, source)
				}
				step.Replaces = occupantAt(at)
				if there := project.Obstacle(at); there != "" {
					step.Problems = append(step.Problems, there+" is there; remove it first")
				}
			}
			if step.Replaces != "" {
				if image.CheckWritable(at) != nil {
					step.Problems = append(step.Problems, "a write-protected file is there")
				} else if !opts.Replace {
					step.Problems = append(step.Problems, "a different file is there; --replace overwrites it")
				}
			}
			steps = append(steps, asRebuild(step, entry, plan.Base))
		}
	}

	refuseForeignBuilds(steps, hostArch)
	steps = reorderBaseFirst(steps, plan.Base)
	skip(steps, opts)
	kept := prune(steps)
	yieldSharedNames(kept, opts)
	kept, missed := narrow(kept, opts, plan.Base)
	if len(missed) > 0 {
		plan.Problems = append(plan.Problems, missed...)
		return plan
	}
	if problems := checkInputs(kept, opts.Inputs); len(problems) > 0 {
		plan.Problems = append(plan.Problems, problems...)
		return plan
	}
	markProject(root, kept, opts)
	plan.Steps = kept
	return plan
}

// takesInput reports that --input names an input of the step's artifact, so a copy from a registry is not what was asked for.
func takesInput(step Step) bool { return len(step.Inputs) > 0 && !step.Unbuildable }

// withInputs records on step which of its inputs --input names, and whether a question is left that nothing answers.
//   - A recipe that cannot be read is left as it is. The rebuild reports it.
func withInputs(step Step, entry *lock.Entry, overrides []build.InputOverride) Step {
	if len(overrides) == 0 {
		return step
	}
	read, err := build.ReadLockedInputs(entry.Manifest, entry.Sources)
	if err != nil {
		return step
	}
	named := map[string]bool{}
	for _, o := range overrides {
		named[o.Name] = true
	}
	step.declared = read.Declared
	for _, name := range read.Declared {
		if named[name] {
			step.Inputs = append(step.Inputs, name)
		}
	}
	step.RequiresInput = slices.ContainsFunc(read.Asked, func(a recipe.Asked) bool { return !named[a.Name] })
	return step
}

// checkInputs refuses an --input that no overlay of the plan can take, and one that several declare.
//   - The refusal names the input and what is declared, and never holds the source.
func checkInputs(steps []Step, overrides []build.InputOverride) []string {
	var problems []string
	declaredBy := map[string][]string{}
	seen := map[string]bool{}
	for _, step := range steps {
		if seen[step.Artifact] {
			continue
		}
		seen[step.Artifact] = true
		for _, name := range step.declared {
			declaredBy[name] = append(declaredBy[name], step.Name)
		}
	}
	names := make([]string, 0, len(overrides))
	for _, o := range overrides {
		names = append(names, o.Name)
	}
	slices.Sort(names)
	for _, name := range names {
		switch builds := declaredBy[name]; {
		case len(builds) == 0:
			problems = append(problems, fmt.Sprintf("--input %s: no overlay of this restore has an input called %s%s",
				name, name, declaredNames(declaredBy)))
		case len(builds) > 1:
			problems = append(problems, fmt.Sprintf("--input %s: %s all declare it. Restore one of them",
				name, strings.Join(builds, ", ")))
		}
	}
	return problems
}

// declaredNames is ". The inputs are a, b" for the inputs the plan's overlays declare, or "" when there are none.
func declaredNames(declaredBy map[string][]string) string {
	if len(declaredBy) == 0 {
		return ""
	}
	return ". The inputs are " + strings.Join(sortedKeys(declaredBy), ", ")
}

// asCopy makes a missing project path a copy of what source, the name pin's step, provides.
//   - How the artifact is acquired, and what prevents it, belongs to source.
func asCopy(step, source Step) Step {
	step.Action, step.Found = ActionCopy, source.Found
	step.Problems, step.Remotes, step.RequiresInput = nil, nil, false
	return step
}

// asRebuild records on a rebuild what only a rebuild depends on.
//   - A recipe this client cannot read is its problem. A copy that is adopted or fetched never opens it.
//   - The project's root is recorded on one that runs over it. A definition build bootstraps its own.
func asRebuild(step Step, entry *lock.Entry, root string) Step {
	if step.Action != ActionBuild {
		return step
	}
	if entry.NoRebuild != "" {
		step.Problems = append(step.Problems, entry.NoRebuild)
	}
	if step.Artifact != root && entry.Manifest.BuildType != meta.BuildTypeDef {
		step.Root = root
	}
	return step
}

// skip settles which rebuilds are not attempted beyond those already carrying a problem. steps are dependency-first, the root first.
//   - One another producer holds, with no job to wait on, gets that as its problem.
//   - A rebuild over a skipped artifact takes it as its cause, and so does a copy of one.
//   - An artifact one of its steps still provides holds back nothing.
//   - One whose recipe asks for input, with no answers and no one to ask, gets its own problem.
func skip(steps []Step, opts Options) {
	lost := map[string]string{} // skipped artifact -> the skipped one at the bottom
	provided := map[string]bool{}
	for i := range steps {
		step := &steps[i]
		if held := opts.busy[stepKey(*step)]; held != "" && len(step.Problems) == 0 {
			step.Problems = append(step.Problems, held)
		}
		if len(step.Problems) == 0 && (step.Action == ActionBuild || step.Action == ActionCopy) {
			for _, needed := range step.needs() {
				if cause, ok := lost[needed]; ok {
					step.Cause = cause
					break
				}
			}
			if step.Action == ActionBuild && step.Cause == "" && step.RequiresInput && len(opts.Answers[step.Artifact]) == 0 && !opts.waived[stepKey(*step)] {
				if reason := opts.unanswered[step.Artifact]; reason != "" {
					step.Problems = append(step.Problems, reason)
				} else if opts.Ask == nil && !opts.askable {
					step.Problems = append(step.Problems, "requires input, and there is nothing to answer with")
				}
			}
		}
		switch {
		case !step.Skipped():
			provided[step.Artifact] = true
			delete(lost, step.Artifact)
		case provided[step.Artifact]:
		case step.Cause != "":
			lost[step.Artifact] = step.Cause
		default:
			lost[step.Artifact] = step.Artifact
		}
	}
}

// reorderBaseFirst moves the project's root to the front of a dependency-ordered plan.
//   - Nothing in the manifest graph points at it, since no #DEP: may name an os artifact.
//   - Every conda or script build resolves its root from the lock (build.LockedSpec.Base) and needs it to have run.
//   - An os build has no dependencies to violate.
func reorderBaseFirst(steps []Step, baseArtifact string) []Step {
	if baseArtifact == "" {
		return steps
	}
	for i, step := range steps {
		if step.Artifact != baseArtifact {
			continue
		}
		if i == 0 {
			return steps
		}
		out := make([]Step, 0, len(steps))
		out = append(out, step)
		out = append(out, steps[:i]...)
		out = append(out, steps[i+1:]...)
		return out
	}
	return steps
}

// narrow applies opts.Pins and opts.Only to steps, and says which of them names nothing the plan covers.
func narrow(steps []Step, opts Options, baseArtifact string) ([]Step, []string) {
	var missed []string
	if len(opts.Pins) > 0 {
		for _, pin := range opts.Pins {
			if !slices.ContainsFunc(steps, func(s Step) bool { return slices.Contains(s.Requests, pin) }) {
				missed = append(missed, fmt.Sprintf("%s is not a pin this restore covers", pin))
			}
		}
		steps = restrict(steps, baseArtifact, func(s Step) bool {
			return slices.ContainsFunc(s.Requests, func(request string) bool { return slices.Contains(opts.Pins, request) })
		})
	}
	if opts.Only != "" {
		// The restore that sent a job reports a copy that cannot be made. It must not fail the job, which other jobs wait on.
		wanted := func(s Step) bool {
			return s.Artifact == opts.Only && (s.Action != ActionCopy || len(s.Problems) == 0)
		}
		if !slices.ContainsFunc(steps, wanted) {
			missed = append(missed, fmt.Sprintf("--only %s is not an overlay this restore covers", opts.Only))
		}
		steps = restrict(steps, baseArtifact, wanted)
	}
	return steps, missed
}

// restrict drops every step that is neither wanted nor in the closure of a wanted one, keeping the order.
//
//   - Directness is not rewritten. A member some pin also names stays a pin and installs where the destination rule puts it.
//   - The base artifact is always kept. Nothing in the graph depends on it, yet a narrowed restore must resolve its root as an unrestricted one does.
func restrict(steps []Step, baseArtifact string, wanted func(Step) bool) []Step {
	needed := map[string]bool{baseArtifact: true}
	keep := make([]bool, len(steps))
	for i := len(steps) - 1; i >= 0; i-- {
		step := steps[i]
		if (!needed[step.Artifact] || step.Action == ActionCopy) && !wanted(step) {
			continue
		}
		keep[i] = true
		if step.Action == ActionCopy {
			needed[step.Artifact] = true
			continue
		}
		for _, dependency := range step.DependsOn {
			needed[dependency] = true
		}
	}
	kept := make([]Step, 0, len(steps))
	for i, step := range steps {
		if keep[i] {
			kept = append(kept, step)
		}
	}
	return kept
}

// yieldSharedNames gives the bare name to the pin whenever a kept build dependency shares it, marking the dependency store-only.
//   - The flat name answers `exec -o`, `list` and other checkouts, so it belongs to what someone asked for.
//   - Left to the store, the first installer wins, and dependencies are built first.
//   - Deciding it in the plan makes a dry run show what the restore will do.
//   - Only two identities of one name ever contend.
func yieldSharedNames(steps []Step, opts Options) {
	pinned := map[string]bool{}
	for _, step := range steps {
		if step.Direct && step.Destination == "" {
			pinned[step.Name] = true
		}
	}
	for i, step := range steps {
		if step.Direct || step.Destination != "" || isTransient(step, opts) {
			continue
		}
		steps[i].StoreOnly = pinned[step.Name]
	}
}

// occupantAt describes the artifact already at a project destination that does not answer the lock, or "" when the path is free.
//   - It is read only for a step that will write there: a restore renames over any regular .sqf, so this is the plan's one chance to say what is about to be lost.
//   - A file that is unreadable or yields no keys is still reported.
func occupantAt(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	artifact, err := compare.Read(path)
	if err != nil {
		return "an unreadable file"
	}
	if identity := artifact.IdentityRef().Digest(); identity != "" {
		return identity
	}
	return "a file with no verifiable keys"
}

// split separates pins by where the artifact must end up: named ones go where the
// store's destination rule puts them, `path:` ones to a declared place in the project.
//   - A named pin is satisfied by a copy in any images root; a project path must exist at one exact location.
//   - An artifact pinned both ways is in both.
func split(selection lock.Selection) (named map[string][]string, destinations map[string]map[string][]string) {
	named = map[string][]string{}
	destinations = map[string]map[string][]string{}
	for _, request := range sortedKeys(selection.Artifacts) {
		artifact := selection.Artifacts[request]
		destination, isPath := strings.CutPrefix(request, lock.PathPrefix)
		if !isPath {
			named[artifact] = append(named[artifact], request)
			continue
		}
		if destinations[artifact] == nil {
			destinations[artifact] = map[string][]string{}
		}
		destinations[artifact][destination] = append(destinations[artifact][destination], request)
	}
	return named, destinations
}

// classify decides how one step is satisfied, and records on it what keeps that from happening.
//   - found is the only difference between a named artifact and a project path: images roots versus the declared path. A miss is handled the same either way.
func classify(step Step, keys meta.Keys, hostArch string, opts Options,
	found func() (store.Candidate, bool)) Step {

	if candidate, ok := found(); ok {
		step.Action, step.Path, step.Layout = ActionAdopt, candidate.Path, candidate.Layout
		if candidate.Identity != keys.Identity {
			step.Found = candidate.Identity
		}
		return step
	}

	// Only a miss has to be acquired, so only a miss has to run here.
	// A build dependency is judged through what builds over it.
	if reason := runsOn(step.Arch, hostArch); reason != "" && step.Direct {
		step.Problems = append(step.Problems, reason)
	}
	switch {
	// --no-prebuilt chooses building over fetching, so it has nothing to say
	// about an artifact that cannot be built: skipping the fetch there would
	// refuse the restore rather than take the other route.
	case len(step.Remotes) > 0 && ((!opts.SkipPrebuilt && !takesInput(step)) || step.Unbuildable):
		step.Action = ActionFetch
	case step.Unbuildable:
		// Refused while planning rather than attempted: a frozen environment was
		// captured, not built, so no source it could be rebuilt from exists
		// anywhere.
		step.Action = ActionUnavailable
		step.Problems = append(step.Problems,
			"a snapshot, and the lock records no registry that holds it, so it cannot be restored")
	default:
		step.Action = ActionBuild
	}
	return step
}

// refuseForeignBuilds reports a pin whose rebuild needs a tool built for another architecture.
//   - A rebuild runs its closure, so it works only where every artifact in it that is missing runs.
//   - A registry copy is the other way to get such a pin, and --no-prebuilt cannot be honoured for it.
//   - steps are dependency-first.
func refuseForeignBuilds(steps []Step, hostArch string) {
	foreign := map[string]string{} // artifact -> the missing artifact it cannot run without
	for i, step := range steps {
		if step.Action == ActionAdopt || step.Action == ActionCopy {
			continue
		}
		culprit := ""
		if runsOn(step.Arch, hostArch) != "" {
			culprit = fmt.Sprintf("%s, which runs on %s only", step.Name, step.Arch)
		}
		if step.Action == ActionBuild {
			for _, dependency := range step.DependsOn {
				if culprit == "" {
					culprit = foreign[dependency]
				}
			}
		}
		if culprit == "" {
			continue
		}
		foreign[step.Artifact] = culprit
		if step.Direct && step.Action == ActionBuild && runsOn(step.Arch, hostArch) == "" {
			steps[i].Problems = append(steps[i].Problems, fmt.Sprintf(
				"cannot be rebuilt on %s: it builds over %s; a registry copy is the way to get it",
				hostArch, culprit))
		}
	}
}

// prune drops closure-only steps nothing needs.
//   - A closure entry is a build dependency: it exists to rebuild its dependent at the locked identity.
//   - When that dependent is adopted or fetched instead, the input is never opened.
//   - Need flows backwards along edges from steps that will build, so it walks the order in reverse.
//   - A skipped rebuild needs only what is skipped beneath it, so the cause stays in the plan.
//   - A fetch does not propagate need.
func prune(steps []Step) []Step {
	skipped := map[string]bool{}
	for _, step := range steps {
		if step.Skipped() {
			skipped[step.Artifact] = true
		}
	}
	needed := make(map[string]bool, len(steps))
	for i := len(steps) - 1; i >= 0; i-- {
		step := steps[i]
		if step.Direct {
			needed[step.Artifact] = true
		}
		if needed[step.Artifact] && step.Action == ActionBuild {
			for _, dependency := range step.DependsOn {
				if !step.Skipped() || skipped[dependency] {
					needed[dependency] = true
				}
			}
		}
	}
	kept := make([]Step, 0, len(steps))
	for _, step := range steps {
		if needed[step.Artifact] {
			kept = append(kept, step)
		}
	}
	return kept
}

func sorted(in []string) []string {
	out := slices.Clone(in)
	sort.Strings(out)
	return out
}

func sortedKeys[V any](in map[string]V) []string {
	out := make([]string, 0, len(in))
	for key := range in {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// runsOn reports why an artifact cannot be materialized on this host, or "".
// noarch runs anywhere; anything else runs only where it was built, because
// nothing infers portability — a recipe declares it or it is absent.
func runsOn(arch, hostArch string) string {
	switch arch {
	case "":
		return "the overlay records no architecture"
	case meta.ArchNone, hostArch:
		return ""
	default:
		return fmt.Sprintf("built for %s, this host is %s", arch, hostArch)
	}
}

// inboundEdges maps each artifact to the edge that depends on it, keeping the
// strictest role: data pins content, app pins a version, history pins nothing. An
// artifact reached as data by one dependent and as history by another must satisfy
// the data claim, or that dependent's equivalence would move.
func inboundEdges(verified *lock.Verified) map[string]meta.Dependency {
	rank := map[string]int{meta.RoleData: 2, meta.RoleApp: 1, meta.RoleHistory: 0}
	out := map[string]meta.Dependency{}
	for _, entry := range verified.Entries {
		for _, dep := range entry.Manifest.Dependencies {
			artifact := lock.EntryPath(capsule.EntryName(dep.Name, dep.Identity.Digest()))
			if held, ok := out[artifact]; !ok || rank[dep.Role] > rank[held.Role] {
				out[artifact] = dep
			}
		}
	}
	return out
}

// dependsOn is the artifact paths one entry's edges point at, sorted. Verify has
// already established that each resolves, so this only has to name them.
func dependsOn(verified *lock.Verified, entry *lock.Entry) []string {
	var out []string
	for _, dep := range entry.Manifest.Dependencies {
		for path, candidate := range verified.Entries {
			if candidate.Manifest.Name == dep.Name && candidate.Identity == dep.Identity {
				out = append(out, path)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// topological orders the reachable closure so every artifact follows the ones
// it depends on, and reports a cycle rather than looping forever.
//
// A capsule cannot contain a cycle — a dependency image existed before the
// artifact that mounted it — but a hand-edited lock is untrusted input and gets
// checked anyway.
func topological(verified *lock.Verified) ([]string, string) {
	const (
		unvisited = 0
		active    = 1
		done      = 2
	)
	state := map[string]int{}
	var order []string
	var cycle string

	var visit func(artifact string, trail []string)
	visit = func(artifact string, trail []string) {
		switch state[artifact] {
		case done:
			return
		case active:
			if cycle == "" {
				cycle = fmt.Sprintf("dependency cycle: %s", cycleText(append(trail, artifact)))
			}
			return
		}
		state[artifact] = active
		entry, ok := verified.Entries[artifact]
		if ok {
			for _, dep := range dependsOn(verified, entry) {
				visit(dep, append(trail, artifact))
			}
		}
		state[artifact] = done
		if ok {
			order = append(order, artifact)
		}
	}

	reachable := make([]string, 0, len(verified.Reachable))
	for artifact := range verified.Reachable {
		reachable = append(reachable, artifact)
	}
	sort.Strings(reachable)
	for _, artifact := range reachable {
		visit(artifact, nil)
	}
	return order, cycle
}

func cycleText(trail []string) string {
	out := trail[0]
	for _, artifact := range trail[1:] {
		out += " → " + artifact
	}
	return out
}

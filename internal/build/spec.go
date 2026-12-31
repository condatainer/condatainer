package build

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// A build has four parts, split by lifetime — Spec, Options, Workspace, Target —
// and BuildObject holds them.

// Spec is the complete description of the image to produce: what is being built,
// never how this invocation was launched.
type Spec struct {
	Image        ImageSpec
	Source       SourceSpec
	Base         string // absolute path to the root this build runs inside; empty when none
	Dependencies []string
}

// ImageSpec is what the image is: the identity both documents record, plus what
// loading it does to the environment.
type ImageSpec struct {
	Name        string
	Type        artifact.Type
	Description string
	URL         string
	// Prefix is where the payload goes, /cnt/<name> for app and data and empty
	// for os. Env holds the recipe's #ENV: contributions with {prefix}
	// intact, substituted when the image is loaded.
	Prefix string
	Env    []meta.EnvVar
	// Noarch is set when every #INPUT: line of the recipe is arch=noarch. Without it
	// the artifact runs only where it was built.
	Noarch bool
	// License is the recipe's #LICENSE:, verbatim. Redistribute is its
	// #REDISTRIBUTE: answer, nil when it did not answer. Both are recorded and
	// read at push time; neither enters a key preimage.
	License      string
	Redistribute *bool
}

// SourceSpec is what the build runs. Exactly one of the three kinds is set, and
// which one it is *is* the build type — see BuildType. The remaining fields
// describe the source whichever kind it turned out to be.
type SourceSpec struct {
	Script     *ScriptSource
	Definition *DefinitionSource
	Conda      *CondaSource

	// Placeholders are the selected #PH: values. The embedded recipe keeps its
	// {{placeholder}} tokens, so this is the only record of which variant of a
	// template was built.
	Placeholders map[string]string
	// Vars are the values the #VAR: lines gave that variant.
	Vars map[string]string
	// TargetTemplate is the #TARGET: the name was rendered from; empty when the
	// recipe is not a template.
	TargetTemplate string
	// RequiresInput reports that the recipe declared asked #INPUT: prompts. The
	// answers are execution input and are never recorded — this
	// says only that a rebuild needs a human.
	RequiresInput bool
	// Inputs are the #INPUT: inputs this build downloaded, by name and digest,
	// set once they have arrived. Empty before the fetch and for a recipe that
	// declares none, which is why the identity of a source-declaring build
	// cannot be predicted until then.
	Inputs []meta.InputFile
	// Collection is the URL of the recipe collection this build came from,
	// recorded as manifest build.source. Empty for a Conda build, a local file,
	// or a collection that declares none.
	//
	// Not "Source": this struct is already reached as spec.Source, and it holds
	// the build's own inputs rather than anything about where they were
	// published from.
	Collection string
}

// SourceFile is a build input captured during resolution, already expanded.
// Data rather than a path, so the origin stops mattering once resolution is done.
type SourceFile struct {
	Name string
	Data []byte
}

// ScriptSource is a recipe run as a shell script.
type ScriptSource struct {
	File    SourceFile
	Prompts []string // every question put to the user, in answer order; the answers are execution input
}

// DefinitionSource is an Apptainer definition.
type DefinitionSource struct {
	File SourceFile
	// From holds the upstream image of each stage that has one, in stage order,
	// resolved before the build runs.
	From []meta.From
}

// CondaSource is a micromamba environment. Exactly one of the three inputs is set.
type CondaSource struct {
	Package  *CondaPackage // a single name/version
	Packages []string      // an explicit list
	File     *SourceFile   // a YAML or explicit-spec input

	// Channels are the configured channels the solve was offered, in priority
	// order. Captured here rather than read from config when the manifest is
	// rendered, so the manifest stays a projection of Spec and nothing else.
	Channels []string
}

// CondaPackage is one primary package.
type CondaPackage struct {
	Name           string
	Version        string
	ChannelPackage string // channel-annotated spec, e.g. "bioconda::star"
}

// BuildType reports how this image is produced, derived from which source is set
// rather than stored beside it — storing it would need a rule that the two agree.
func (s SourceSpec) BuildType() BuildType {
	switch {
	case s.Conda != nil:
		return BuildTypeConda
	case s.Definition != nil:
		return BuildTypeDef
	case s.Script != nil:
		return BuildTypeScript
	}
	return ""
}

// RecipeFile returns the recipe this build embeds at /.cnt/recipe, and whether
// there is one. A Conda build has none: its inputs are the exports captured from
// the environment it installed, not the request that produced it.
func (s SourceSpec) RecipeFile() (SourceFile, bool) {
	switch {
	case s.Script != nil:
		return s.Script.File, true
	case s.Definition != nil:
		return s.Definition.File, true
	}
	return SourceFile{}, false
}

// File returns the source file this build materializes into the workspace, and
// whether there is one. A single Conda package or package list has none.
func (s SourceSpec) File() (SourceFile, bool) {
	switch {
	case s.Script != nil:
		return s.Script.File, true
	case s.Definition != nil:
		return s.Definition.File, true
	case s.Conda != nil && s.Conda.File != nil:
		return *s.Conda.File, true
	}
	return SourceFile{}, false
}

// Options is what this invocation chose, as opposed to what the image is.
type Options struct {
	Update      bool
	ScriptSpecs *model.ScriptSpecs // resolved resource spec; never nil once built
}

// Workspace is where a build does its work. All of it is removed afterwards.
type Workspace struct {
	BaseRoot string // selected fast/stable scratch root
	Root     string // producer-private BaseRoot/build_<name>/<owner>
	BuildDir string // Root/work, holding the three below
	CntDir   string // BuildDir/cnt — payload root, bound as /cnt
	TmpDir   string // BuildDir/tmp — scratch, bound as /cnt_tmp
	MetaDir  string // BuildDir/.cnt — runtime and manifest, staged before packing
	Source   string // materialized script, definition, or Conda input file
	Sandbox  string // Root/rootfs — the root apptainer builds; "" unless a definition
	isDef    bool   // retained so adopting a scheduler lock can re-site the workspace; decides the recipe's extension
}

// UsesSandbox reports whether the build's product is a directory apptainer
// writes rather than a payload assembled under CntDir. Only a definition is.
func (w Workspace) UsesSandbox() bool { return w.Sandbox != "" }

// Target is where the finished image lands.
type Target struct {
	Path     string // the installed image
	Prepared string // temporary output, renamed over Path on success
	Lock     string // Path + ".lock"
}

// ScratchPath is where a build's scratch space appears inside the container,
// whichever workspace mode is in use — it is what $CNT_BUILD_TMPDIR points at.
const ScratchPath = "/cnt_tmp"

// activateScriptVar names the file a recipe appends its activate script to.
const activateScriptVar = "CNT_BUILD_ACTIVATE_SCRIPT"

// stagedActivateScript is that file in an app build. The build moves it into the payload after the recipe,
// since a prefix that already holds a file is refused by micromamba and git clone.
const stagedActivateScript = ScratchPath + "/.cnt-activate.sh"

// osActivateScript is that file in a definition build. Stacked images merge the folder, and a file hides another of its name.
func osActivateScript(name string) string {
	return "/.singularity.d/env/91-cnt-" + image.EncodeArtifactName(name) + ".sh"
}

// buildResources is what a build's resource variables describe. A build is one process, so NCPU is the CPUs of the whole build.
func buildResources(specs *model.ScriptSpecs) *model.ResourceSpec {
	effRS := EffectiveResourceSpec(specs)
	cpus := effRS.CpusPerRank
	if effRS.RanksPerNode > 1 {
		cpus *= effRS.RanksPerNode
	}
	return &model.ResourceSpec{
		Nodes:        1,
		RanksPerNode: 1,
		CpusPerRank:  cpus,
		MemPerRankMB: effRS.MemPerRankMB,
		MemPerCpuMB:  effRS.MemPerCpuMB,
		MemPerNodeMB: effRS.MemPerNodeMB,
	}
}

// buildEnv is the environment a script recipe runs with: the image from Spec,
// the machine from Options. The resource variables are appended under their short
// names and as CNT_ copies. Only an app gets an activate script.
func buildEnv(spec Spec, opts Options) []string {
	typ := spec.Image.Type
	if typ == "" {
		typ = artifact.TypeApp
	}
	prefix := spec.Image.Prefix
	if prefix == "" {
		prefix = meta.Prefix(spec.Image.Name, typ)
	}

	// CNT_BUILD_NAME is the complete name and there is no CNT_BUILD_VERSION: not every image
	// has one version axis. A recipe that varies by version uses a #PH: instead.
	env := jobscript.ResourceEnvVars(buildResources(opts.ScriptSpecs))
	if typ == artifact.TypeApp {
		env = append(env, activateScriptVar+"="+stagedActivateScript)
	}
	return append(env,
		"CNT_BUILD_NAME="+spec.Image.Name,
		"CNT_BUILD_TYPE="+string(typ),
		"CNT_BUILD_PREFIX="+prefix,
		"CNT_BUILD_TMPDIR="+ScratchPath,
		"TMPDIR="+ScratchPath,
		"CNT_LEVEL=1",
	)
}

// Manifest renders what the image records about itself and where it came from. A
// projection of Spec and nothing else, so no host, job ID, local path or
// asked answer can reach it — none of them is in Spec to begin with.
func (s Spec) Manifest() meta.Manifest {
	return meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          s.Image.Name,
		Type:          s.Image.Type,
		BuildType:     s.Source.BuildType(),
		Description:   s.Image.Description,
		URL:           s.Image.URL,
		License:       s.Image.License,
		Redistribute:  s.Image.Redistribute,
		Platform:      s.platform(),
		Source:        s.sourceBlock(),
		Build:         s.buildBlock(),
	}
}

// platform is where this artifact was built and where it may run. Only a recipe
// whose #INPUT: lines are all arch=noarch is portable. Nothing infers portability,
// because getting it wrong does not crash, it silently returns wrong answers.
func (s Spec) platform() meta.Platform {
	if s.Image.Noarch {
		return meta.Platform{OS: "linux", Arch: meta.ArchNone}
	}
	return meta.NativePlatform()
}

// sourceBlock describes what the image was built from. Files is left to the
// caller: what is embedded is decided when it is staged, and a manifest that
// named a file the image does not carry would be worse than one that named none.
func (s Spec) sourceBlock() meta.Source {
	return meta.Source{
		Placeholders:   s.Source.Placeholders,
		Vars:           s.Source.Vars,
		TargetTemplate: s.Source.TargetTemplate,
		Env:            s.Image.Env,
		RequiresInput:  s.Source.RequiresInput,
		Inputs:         s.Source.Inputs,
	}
}

// buildBlock is what the build knew and the recipe does not say. Created is not
// set here: a timestamp is not in Spec, so stageMetadata stamps it.
func (s Spec) buildBlock() meta.Build {
	block := meta.Build{Source: s.Source.Collection}
	switch {
	case s.Source.Conda != nil:
		block.Channels = s.Source.Conda.Channels
	case s.Source.Definition != nil:
		block.From = s.Source.Definition.From
	}
	return block
}

// Upstreams returns the definition's upstream images, in stage order.
func (s SourceSpec) Upstreams() []meta.From {
	if s.Definition == nil {
		return nil
	}
	return s.Definition.From
}

// UpstreamDigests returns what each stage's bootstrap reference resolved to.
// A stage with no upstream has no entry, which the record distinguishes from an
// unresolved one, written as meta.Unrecorded.
func (s SourceSpec) UpstreamDigests() []string {
	var out []string
	for _, from := range s.Upstreams() {
		out = append(out, from.Digest)
	}
	return out
}

// Runtime renders the mount-time contract: what the image is called, where its
// payload sits, and what it contributes to the environment. Container setup
// reads this and nothing else, so it repeats the few identity fields it needs
// rather than sending a reader to the manifest for them.
func (s Spec) Runtime() meta.Runtime {
	return meta.Runtime{
		SchemaVersion: meta.SchemaVersion,
		Name:          s.Image.Name,
		Type:          s.Image.Type,
		Description:   s.Image.Description,
		Platform:      s.platform(),
		Prefix:        s.Image.Prefix,
		Env:           s.Image.Env,
	}
}

// envFromRecipe converts a recipe's #ENV: declarations, sorted by name as the keys sort them. Values keep {prefix}
// intact, for the loader to substitute at mount time.
func envFromRecipe(env []recipe.EnvVar) []meta.EnvVar {
	var out []meta.EnvVar
	for _, e := range env {
		out = append(out, meta.EnvVar{
			Key:   e.Key,
			Value: e.Value(nil),
			Note:  e.Note,
		})
	}
	slices.SortFunc(out, func(a, b meta.EnvVar) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// sourceFileName is the workspace filename for a materialized recipe.
func sourceFileName(name string, isDef bool) string {
	base := "cnt--" + strings.ReplaceAll(name, "/", "--")
	if isDef {
		return base + ".def"
	}
	return base + ".sh"
}

// workspaceFor derives the whole path set for a build under root; every
// constructor goes through it. The payload lands on the host. isDef selects the
// recipe's extension and gives the build a sandbox to write its root into.
func workspaceFor(name, root string, isDef bool) Workspace {
	return workspaceForOwner(name, root, isDef, producer.LocalInfo())
}

func workspaceForOwner(name, root string, isDef bool, owner producer.Info) Workspace {
	ownerDir := filepath.Join(root, "build_"+strings.ReplaceAll(name, "/", "_"), producer.Tag(owner))
	buildDir := filepath.Join(ownerDir, "work")
	ws := Workspace{
		BaseRoot: root,
		Root:     ownerDir,
		BuildDir: buildDir,
		CntDir:   filepath.Join(buildDir, "cnt"),
		TmpDir:   filepath.Join(buildDir, "tmp"),
		MetaDir:  filepath.Join(buildDir, meta.DirName),
		Source:   filepath.Join(ownerDir, sourceFileName(name, isDef)),
		isDef:    isDef,
	}
	if isDef {
		ws.Sandbox = filepath.Join(ownerDir, "rootfs")
	}
	return ws
}

// targetFor derives the target paths for an installed image.
//   - Prepared is left empty: it derives from the lock owner, so it is unknowable until the lock is held.
//   - Not yet adopted — see workspaceFor.
func targetFor(path string) Target {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return Target{Path: path, Lock: producer.Path(path)}
}

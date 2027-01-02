package container

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// EnvPrefix is where a writable .img's payload lives inside the container.
// An .img is a working image with no embedded metadata, so it has no recorded
// prefix; a frozen environment records meta.EnvPrefix and so collides with the
// .img it came from through the ordinary prefix check.
const EnvPrefix = meta.EnvPrefix

// Contribution is what one image adds to the container at load time.
//
// An image with no usable metadata yields the zero value and contributes
// nothing — no variables, no PATH entry, no description. It still mounts.
type Contribution struct {
	Name        string
	Type        artifact.Type
	Description string
	Prefix      string
	Configs     map[string]string
	Notes       map[string]string
	// Unset names the variables a writable .img's .env removes from its paired snapshot.
	Unset []string
}

// ContributesBin reports whether this contribution puts <Prefix>/bin on PATH
// and gets its own etc/conda/activate.d sourced. Both an app and a conda
// environment (a writable .img, via imgContribution, or an honestly
// TypeEnv-tagged .sqf) do; TypeOS/TypeData never do, regardless of Prefix.
func (c Contribution) ContributesBin() bool {
	return (c.Type == artifact.TypeApp || c.Type == artifact.TypeEnv) && c.Prefix != ""
}

// resolveImage reads what one image contributes, plus a diagnostic when it contributes
// nothing or under a name its filename disagrees with. runtime.json is the only source
// for a .sqf or .sif: an installed image is immutable and its metadata travels inside
// it, and the manifest is never opened here, so provenance can grow without costing
// every mount. A writable .img is the exception and reads its .env sidecar.
func resolveImage(cleanPath string) (Contribution, *Diagnostic) {
	if utils.IsWritableLayer(cleanPath) {
		return imgContribution(cleanPath)
	}

	rt, err := meta.ReadRuntime(cleanPath)
	if err != nil {
		return Contribution{}, degradeDiagnostic(cleanPath, err)
	}
	// The one comparison rule on the execution path, and only because
	// runtime.json is already in hand: a wrong-architecture image mounts cleanly
	// and fails somewhere further downstream, where the cause is unrecognizable.
	if err := compare.MountAllowed(rt); err != nil {
		return Contribution{}, &Diagnostic{
			Level:   "warn",
			Message: fmt.Sprintf("%s: %v. Its PATH and variables are not set.", filepath.Base(cleanPath), err),
		}
	}

	c := Contribution{
		Name:        rt.Name,
		Type:        rt.Type,
		Description: rt.Description,
		Prefix:      rt.Prefix,
		Configs:     map[string]string{},
		Notes:       map[string]string{},
	}
	for _, env := range rt.Env {
		c.Configs[env.Key] = env.Resolved(rt.Prefix)
		if env.Note != "" {
			c.Notes[env.Key] = strings.ReplaceAll(env.Note, "{prefix}", rt.Prefix)
		}
	}
	if rt.Type == artifact.TypeEnv {
		return c, nil // every environment snapshot records the same name
	}
	return c, nameDiagnostic(cleanPath, rt.Name)
}

// nameDiagnostic warns when an installed image's recorded name is not the one its filename addresses.
//   - It contributes normally either way: the prefix and environment come from runtime.json.
//   - It is confined to the image directories, where a filename is an address.
func nameDiagnostic(cleanPath, recorded string) *Diagnostic {
	if recorded == "" || !inImageDir(cleanPath) {
		return nil
	}
	addressed := image.InstalledName(cleanPath)
	if addressed == recorded {
		return nil
	}
	return &Diagnostic{
		Level:   "warn",
		Message: fmt.Sprintf("%s contains %s but is installed as %s.", filepath.Base(cleanPath), recorded, addressed),
	}
}

// inImageDir reports whether path sits directly in a configured image directory,
// which is the set ScanOverlays indexes by filename.
func inImageDir(path string) bool {
	dir := filepath.Clean(filepath.Dir(path))
	for _, d := range config.GetImageSearchPaths() {
		if filepath.Clean(d) == dir {
			return true
		}
	}
	return false
}

// degradeDiagnostic turns a failed runtime read into the message the user sees.
//   - An image with no metadata is expected, such as a plain Apptainer .sif, so that is no warning.
//   - A damaged image, and a read that failed for another reason, are told apart.
func degradeDiagnostic(path string, err error) *Diagnostic {
	name := filepath.Base(path)
	switch {
	case errors.Is(err, meta.ErrNoRuntime):
		return &Diagnostic{
			Level:   "info",
			Message: name + " has no CondaTainer metadata, so its PATH and variables are not set.",
		}
	case errors.Is(err, tool.ErrCorrupt):
		return &Diagnostic{
			Level:   "warn",
			Message: name + " is damaged or not an overlay, so its PATH and variables are not set.",
		}
	default:
		return &Diagnostic{
			Level:   "warn",
			Message: fmt.Sprintf("Cannot read the metadata of %s, so its PATH and variables are not set: %v", name, err),
		}
	}
}

// imgContribution reads a writable .img's sidecar.
//   - An .img is mutable working state, so its environment lives beside it and can be edited without a rebuild.
//   - Its Type is TypeEnv, as an env-typed .sqf snapshot reports, so both forms of a conda environment reach PATH and activation through the one ContributesBin() check.
func imgContribution(imgPath string) (Contribution, *Diagnostic) {
	c := Contribution{
		Type:    artifact.TypeEnv,
		Prefix:  EnvPrefix,
		Configs: map[string]string{},
		Notes:   map[string]string{},
	}

	sidecar, problems, err := ReadEnvSidecar(imgPath)
	if err != nil {
		return c, &Diagnostic{
			Level:   "warn",
			Message: fmt.Sprintf("Unable to read overlay env %s.env: %v", imgPath, err),
		}
	}
	c.Description, c.Unset = sidecar.Description, sidecar.Unset
	for _, v := range sidecar.Vars {
		c.Configs[v.Key] = strings.ReplaceAll(v.Value, "{prefix}", EnvPrefix)
		if v.Note != "" {
			c.Notes[v.Key] = strings.ReplaceAll(v.Note, "{prefix}", EnvPrefix)
		}
	}
	if bad, ok := notation.InFile(imgPath+".env", problems...).(*notation.FileError); ok {
		return c, &Diagnostic{Level: "warn", Message: "Warnings in " + bad.File + ":\n" + bad.Lines()}
	}
	return c, nil
}

// ErrEnvLine is the kind of error for a .env with a line that is neither NAME=value, unset NAME, a comment nor blank.
var ErrEnvLine = errors.New("not a valid .env line")

// EnvSidecar is what a .env holds: the variables it sets, the names it removes from the paired snapshot, and the overlay's #DESC:.
type EnvSidecar struct {
	Vars        []meta.EnvVar
	Unset       []string
	Description string
}

// ReadEnvSidecar reads the .env beside a writable overlay, with {prefix} left intact: substituting it is the caller's job, since a frozen artifact keeps the token and resolves it at load time.
//   - A missing sidecar is not an error.
//   - A line that cannot be read is left out and returned in problems, each a *notation.Error with its line.
func ReadEnvSidecar(imgPath string) (sidecar EnvSidecar, problems []error, err error) {
	return readEnvSidecar(imgPath)
}

// ReadEnvSidecarStrict is ReadEnvSidecar for a caller that cannot lose a line: every line that cannot be read is one error, an ErrEnvLine that names the file and each line.
func ReadEnvSidecarStrict(imgPath string) (EnvSidecar, error) {
	sidecar, problems, err := readEnvSidecar(imgPath)
	if err == nil && len(problems) > 0 {
		bad := notation.InFile(imgPath+".env", problems...).(*notation.FileError)
		bad.Kind = ErrEnvLine
		err = bad
	}
	return sidecar, err
}

func readEnvSidecar(imgPath string) (EnvSidecar, []error, error) {
	text, err := os.ReadFile(imgPath + ".env")
	if err != nil {
		if os.IsNotExist(err) {
			return EnvSidecar{}, nil, nil
		}
		return EnvSidecar{}, nil, err
	}
	sidecar, problems, err := parseEnvSidecar(text)
	if err != nil {
		return EnvSidecar{}, nil, fmt.Errorf("%s.env: %w", imgPath, err)
	}
	return sidecar, problems, nil
}

// parseEnvSidecar reads the text of a .env. A line that cannot be read is left out and returned in problems.
func parseEnvSidecar(text []byte) (sidecar EnvSidecar, problems []error, err error) {
	description, problems := sidecarDescription(text)
	sidecar.Description = description
	setAt, unsetAt := map[string]int{}, map[string]int{}
	scanner := bufio.NewScanner(bytes.NewReader(text))
	for number := 1; scanner.Scan(); number++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		v, unset, err := parseEnvLine(line)
		if err == nil && unset && setAt[v.Key] > 0 {
			err = fmt.Errorf("%s is unset here and set on line %d", v.Key, setAt[v.Key])
		} else if err == nil && !unset && unsetAt[v.Key] > 0 {
			err = fmt.Errorf("%s is set here and unset on line %d", v.Key, unsetAt[v.Key])
		}
		if err != nil {
			problems = append(problems, &notation.Error{Line: number, Err: err})
			continue
		}
		if unset {
			unsetAt[v.Key] = number
			if !slices.Contains(sidecar.Unset, v.Key) {
				sidecar.Unset = append(sidecar.Unset, v.Key)
			}
			continue
		}
		setAt[v.Key] = number
		sidecar.Vars = append(sidecar.Vars, v)
	}
	if err := scanner.Err(); err != nil {
		return EnvSidecar{}, nil, err
	}
	return sidecar, problems, nil
}

// UnsetEnvVars returns those of vars that neither the .env of a writable overlay nor its paired snapshot sets, or unsets.
func UnsetEnvVars(imgPath string, vars []meta.EnvVar) ([]meta.EnvVar, error) {
	sidecar, _, err := readEnvSidecar(imgPath)
	if err != nil {
		return nil, err
	}
	return undecidedVars(imgPath, sidecar, vars)
}

// undecidedVars is UnsetEnvVars with sidecar as what the .env holds.
func undecidedVars(imgPath string, sidecar EnvSidecar, vars []meta.EnvVar) ([]meta.EnvVar, error) {
	known := map[string]bool{}
	for _, name := range sidecar.Unset {
		known[name] = true
	}
	decided := sidecar.Vars
	if snapshot := LookupSnapshot(imgPath).Path; snapshot != "" {
		rt, err := meta.ReadRuntime(snapshot)
		if err != nil {
			return nil, err
		}
		decided = append(decided, rt.Env...)
	}
	for _, v := range decided {
		known[v.Key] = true
	}
	var out []meta.EnvVar
	for _, v := range vars {
		if !known[v.Key] {
			out = append(out, v)
		}
	}
	return out, nil
}

// AddEnvVars adds those of vars that UnsetEnvVars returns to the end of the .env of a writable overlay, and returns them. What the file holds stays as written.
func AddEnvVars(imgPath string, vars []meta.EnvVar) ([]meta.EnvVar, error) {
	add, err := UnsetEnvVars(imgPath, vars)
	if err != nil || len(add) == 0 {
		return nil, err
	}
	path := imgPath + ".env"
	open := func() (*os.File, error) { return os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0) }
	text, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		open = func() (*os.File, error) { return utils.CreateFileNew(path) }
	} else if err != nil {
		return nil, err
	}
	var b strings.Builder
	if len(text) > 0 && text[len(text)-1] != '\n' {
		b.WriteByte('\n')
	}
	for _, v := range add {
		b.WriteString(notation.FormatAssignment(v.Key, v.Value, v.Note))
		b.WriteByte('\n')
	}
	f, err := open()
	if err != nil {
		return nil, err
	}
	_, err = f.WriteString(b.String())
	return add, errors.Join(err, f.Close())
}

// sidecarDescription returns the value of the one #DESC: line in the text of a .env. The line may stand anywhere in the file, and every other comment is skipped.
func sidecarDescription(text []byte) (description string, problems []error) {
	const key = "#DESC"
	first := 0
	for _, a := range append(notation.Scan(text), notation.Stray(text, key)...) {
		if a.Key != key {
			continue
		}
		if first > 0 {
			problems = append(problems, notation.ErrorAt(key, a.Line, "it is written on line %d too, and takes one line", first))
			continue
		}
		first = a.Line
		value, err := notation.Text(a)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		description = value
	}
	return description, problems
}

// parseEnvLine reads one NAME=value line with its ## note, or an unset NAME line. unset is true for the second, and the name is then the Key.
func parseEnvLine(line string) (v meta.EnvVar, unset bool, err error) {
	if name, ok, err := parseUnsetLine(line); ok {
		return meta.EnvVar{Key: name}, true, err
	}
	name, value, note, ok, err := notation.Assignment(line)
	switch {
	case err != nil:
		return meta.EnvVar{}, false, err
	case !ok:
		return meta.EnvVar{}, false, errors.New("there is no =")
	case !utils.IsVariableName(name):
		return meta.EnvVar{}, false, notAVariableName(name)
	}
	return meta.EnvVar{Key: name, Value: value, Note: note}, false, nil
}

// parseUnsetLine reads `unset NAME`, with an optional ## note. ok is false for any other line, and err is set for an unset line that is not valid.
func parseUnsetLine(line string) (name string, ok bool, err error) {
	text, _, _ := strings.Cut(line, "##")
	fields := strings.Fields(text)
	if len(fields) == 0 || fields[0] != "unset" || (len(fields) == 1 && strings.Contains(text, "=")) {
		return "", false, nil
	}
	switch {
	case len(fields) != 2 || strings.Contains(text, "="):
		return "", true, errors.New("unset takes one variable name")
	case !utils.IsVariableName(fields[1]):
		return "", true, notAVariableName(fields[1])
	case fields[1] == "PATH":
		return "", true, errors.New("PATH cannot be unset, since CondaTainer builds it")
	}
	return fields[1], true, nil
}

func notAVariableName(name string) error {
	return utils.Accepting(fmt.Errorf("%q is not a variable name", name), ": letters, digits and underscores, not starting with a digit")
}

// CollectOverlayEnv resolves environment variables for the given overlay paths,
// returning configs, notes, and non-fatal diagnostics to present or log. It is
// the one place degradation is reported.
//   - The paths are lowest layer first, and the last one that sets a variable wins.
//   - A PATH an overlay sets is dropped with a warning, since PATH is built from the overlays.
func CollectOverlayEnv(paths []string) (map[string]string, map[string]string, []Diagnostic) {
	configs := map[string]string{}
	notes := map[string]string{}
	var diagnostics []Diagnostic

	type layer struct {
		overlay string
		Contribution
	}
	var layers []layer
	for _, overlay := range paths {
		if overlay == "" {
			continue
		}
		contribution, diag := resolveImage(cleanOverlayPath(overlay))
		if diag != nil {
			diagnostics = append(diagnostics, *diag)
		}
		layers = append(layers, layer{overlay, contribution})
	}

	for _, l := range layers {
		for _, name := range l.Unset {
			snapshot := slices.IndexFunc(layers, func(other layer) bool {
				return PairsWith(cleanOverlayPath(l.overlay), cleanOverlayPath(other.overlay))
			})
			if snapshot < 0 {
				continue
			}
			if _, set := layers[snapshot].Configs[name]; !set {
				continue
			}
			delete(layers[snapshot].Configs, name)
			delete(layers[snapshot].Notes, name)
			diagnostics = append(diagnostics, Diagnostic{Level: "info", Message: fmt.Sprintf("Environment variable %s of %s is removed by %s.env.", name, filepath.Base(cleanOverlayPath(layers[snapshot].overlay)), cleanOverlayPath(l.overlay))})
		}
	}

	for _, l := range layers {
		contribution := l.Contribution
		if _, set := contribution.Configs["PATH"]; set {
			delete(contribution.Configs, "PATH")
			delete(contribution.Notes, "PATH")
			diagnostics = append(diagnostics, ignoredPath(cleanOverlayPath(l.overlay)))
		}

		for key, value := range contribution.Configs {
			if _, exists := configs[key]; exists {
				diagnostics = append(diagnostics, Diagnostic{
					Level:   "info",
					Message: fmt.Sprintf("Environment variable %s is defined in multiple overlays. Using value from %s.", key, l.overlay),
				})
			}
			configs[key] = value
		}
		for key, note := range contribution.Notes {
			notes[key] = note
		}
	}

	return configs, notes, diagnostics
}

// ignoredPath is the warning for an overlay that sets PATH. A writable overlay sets it in its .env, and any other records it.
func ignoredPath(path string) Diagnostic {
	where := path + " records PATH"
	if utils.IsWritableLayer(path) {
		where = path + ".env sets PATH"
	}
	return Diagnostic{Level: "warn", Message: where + ", which is ignored: CondaTainer builds PATH."}
}

// cleanOverlayPath strips the :ro/:rw suffix ResolveOverlayPaths preserves; the
// image and its sidecar live at the bare path.
func cleanOverlayPath(overlay string) string {
	return strings.TrimSuffix(strings.TrimSuffix(overlay, ":ro"), ":rw")
}

// ResolveOverlayEnv resolves a single image's description, env vars and notes for display.
//   - A :ro/:rw suffix on the path is ignored.
//   - A writable .img paired with an env-typed snapshot (LookupSnapshot) reads more than the path it was given: the snapshot's variables are in effect whenever the .img mounts.
//   - They merge as CollectOverlayEnv does, snapshot first and the .img's sidecar on top, with the same "overridden by" diagnostic.
func ResolveOverlayEnv(overlayPath string) (description string, configs, notes map[string]string, diagnostics []Diagnostic) {
	path := cleanOverlayPath(overlayPath)
	paths := []string{path}
	contribution, _ := resolveImage(path)
	description = contribution.Description
	if utils.IsImg(path) {
		if lookup := LookupSnapshot(path); lookup.Path != "" {
			paths = []string{lookup.Path, path}
			if rt, err := meta.ReadRuntime(lookup.Path); err == nil && description == "" {
				description = rt.Description
			}
		}
	}

	configs, notes, diagnostics = CollectOverlayEnv(paths)
	if configs == nil {
		configs = map[string]string{}
	}
	if notes == nil {
		notes = map[string]string{}
	}
	return description, configs, notes, diagnostics
}

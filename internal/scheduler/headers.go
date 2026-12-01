package scheduler

import (
	"encoding"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// ResourceHeaders is what a script's resource headers ask for, from the lines chosen. A field a script does not set is zero or nil.
type ResourceHeaders struct {
	CpusPerTask  int
	MemPerNodeMB int64
	Time         time.Duration
	Gpu          *GpuSpec
}

// resourcesOf converts the values a script's resource headers chose.
func resourcesOf(c jobrequest.Chosen) ResourceHeaders {
	r := ResourceHeaders{CpusPerTask: c.Ncpu, MemPerNodeMB: int64(c.Mem), Time: time.Duration(c.Time)}
	if c.Gpu != nil {
		r.Gpu = &GpuSpec{Type: c.Gpu.Type, Count: c.Gpu.Count}
	}
	return r
}

// jobHeaders is a script's job headers as its kind's reader decoded them, with its slots bound.
type jobHeaders struct {
	request  jobrequest.Request
	subjects jobrequest.Subjects
}

// resourceHeaderKeys are the headers the plain reader reads.
var resourceHeaderKeys = []string{"#NCPU", "#MEM", "#TIME", "#GPU", "#NAME", "#OUTPUT", "#ERROR", "#PARTITION", "#ACCOUNT"}

// ParseResourceHeaders reads the resource headers of a helper script from its annotations: one line each, and no condition.
func ParseResourceHeaders(annotations []utils.Annotation) (ResourceHeaders, error) {
	request, err := readPlainHeaders(annotations)
	chosen, _ := request.Resources.Choose(jobrequest.Subjects{})
	return resourcesOf(chosen), err
}

// readFileHeaders reads the job headers of a script whose kind has no reader of its own yet, such as a build recipe.
//   - A submit description file has its own resource lines, and no header is read from it.
func readFileHeaders(path string) (jobHeaders, error) {
	if strings.HasSuffix(path, ".sub") {
		return jobHeaders{}, nil
	}
	lines, err := readFileLines(path)
	if err != nil {
		return jobHeaders{}, err
	}
	request, err := readPlainHeaders(utils.ScanAnnotations([]byte(strings.Join(lines, "\n"))))
	if err != nil {
		return jobHeaders{}, fmt.Errorf("%w: %s: %w", ErrInvalidHeader, path, err)
	}
	return jobHeaders{request: request}, nil
}

// readPlainHeaders reads the job headers of a recipe or a helper: one line for each, with no condition.
//   - An empty value is the same as no header.
//   - A value that does not parse, an option, or a header written twice is an error naming its line.
//   - What did parse is returned with the error.
func readPlainHeaders(annotations []utils.Annotation) (jobrequest.Request, error) {
	var r jobrequest.Request
	var problems []error
	first := map[string]int{}
	for _, a := range annotations {
		if !slices.Contains(resourceHeaderKeys, a.Key) || a.Value == "" {
			continue
		}
		if line, seen := first[a.Key]; seen {
			problems = append(problems, fmt.Errorf("%s on line %d: already set on line %d", a.Key, a.Line, line))
			continue
		}
		first[a.Key] = a.Line
		if err := setPlain(&r, a); err != nil {
			problems = append(problems, err)
		}
	}
	return r, errors.Join(problems...)
}

// setPlain reads one plain header line into r, through the value type a run script's header reads it with.
func setPlain(r *jobrequest.Request, a utils.Annotation) error {
	value := a.Value
	if a.Key == "#NCPU" || a.Key == "#MEM" || a.Key == "#TIME" || a.Key == "#GPU" {
		head, _, err := utils.SplitOptions(a)
		if err != nil {
			return err
		}
		value = head
	}
	read := func(v encoding.TextUnmarshaler, want string) error {
		if err := v.UnmarshalText([]byte(value)); err != nil {
			return fmt.Errorf("%s on line %d: %q is not %s", a.Key, a.Line, value, want)
		}
		return nil
	}
	c := &r.Control
	switch a.Key {
	case "#NCPU":
		r.Resources.Ncpu = []jobrequest.SlotLine[jobrequest.CPUs]{{Line: a.Line}}
		return read(&r.Resources.Ncpu[0].Value, "a positive whole number")
	case "#MEM":
		r.Resources.Mem = []jobrequest.SlotLine[units.Size]{{Line: a.Line}}
		return read(&r.Resources.Mem[0].Value, "a memory size such as 16 (GiB) or 8G")
	case "#TIME":
		r.Resources.Time = []jobrequest.SlotLine[units.Duration]{{Line: a.Line}}
		return read(&r.Resources.Time[0].Value, "a walltime such as 4 (hours), 4h or 01:30:00")
	case "#GPU":
		r.Resources.Gpu = []jobrequest.SlotLine[jobrequest.GPU]{{Line: a.Line}}
		return read(&r.Resources.Gpu[0].Value, "a GPU request such as 1, a100 or a100:2")
	case "#NAME":
		c.Name.Line = a.Line
		return read(&c.Name.Value, "a name of "+jobrequest.NameChars)
	case "#OUTPUT":
		c.Output = jobrequest.TextLine{Text: jobrequest.Text(value), Line: a.Line}
	case "#ERROR":
		c.Error = jobrequest.TextLine{Text: jobrequest.Text(value), Line: a.Line}
	case "#PARTITION":
		c.Partition = jobrequest.Line[jobrequest.Text]{Value: jobrequest.Text(value), Line: a.Line}
	case "#ACCOUNT":
		c.Account = jobrequest.Line[jobrequest.Text]{Value: jobrequest.Text(value), Line: a.Line}
	}
	return nil
}

// parseHeaderScript reads a script's job headers as the specs of a job.
//   - It returns nil when the script has no job header.
//   - A header is written for no scheduler in particular, so the result carries the host's type and nothing is translated.
//   - A submit description file has its own resource lines and is not read here.
func parseHeaderScript(path string, host SchedulerType, h jobHeaders) (*ParsedScript, error) {
	if strings.HasSuffix(path, ".sub") || !h.request.Requests() {
		return nil, nil
	}
	chosen, err := h.request.Resources.Choose(h.subjects)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidHeader, path, err)
	}
	lines, err := readFileLines(path)
	if err != nil {
		return nil, err
	}
	c := h.request.Control
	spec := headerSpec(resourcesOf(chosen))
	return &ParsedScript{
		Specs: &ScriptSpecs{
			ScriptPath: path,
			Spec:       &spec,
			Control: RuntimeConfig{
				JobName:   string(c.Name.Value),
				Stdout:    string(c.Output.Text),
				Stderr:    string(c.Error.Text),
				Partition: string(c.Partition.Value),
				Account:   string(c.Account.Value),
			},
			HasDirectives: true,
			Conditions:    chosen.Conditions,
			RawFlags:      headerRawLines(lines, chosenLines(chosen), controlLines(c)),
			ScriptType:    host,
		},
		ScriptType:  host,
		FromHeaders: true,
	}, nil
}

// headerSpec is the resource spec a script's resource headers ask for, on the defaults.
func headerSpec(h ResourceHeaders) ResourceSpec {
	spec := GetSpecDefaults()
	spec.Nodes, spec.TasksPerNode = 1, 1
	spec.Override(&ResourceSpec{CpusPerTask: h.CpusPerTask, MemPerNodeMB: h.MemPerNodeMB, Time: h.Time, Gpu: h.Gpu})
	return spec
}

// chosenLines are the lines the resource headers were chosen from.
func chosenLines(c jobrequest.Chosen) []int {
	var out []int
	for _, line := range c.Lines {
		out = append(out, line)
	}
	return out
}

// controlLines are the lines of the job control headers that are written.
func controlLines(c jobrequest.Control) []int {
	var out []int
	for _, line := range []int{c.Name.Line, c.Output.Line, c.Error.Line, c.Partition.Line, c.Account.Line} {
		if line > 0 {
			out = append(out, line)
		}
	}
	return out
}

// headerRawLines returns the header lines with the given numbers, as written, in the order of the file.
func headerRawLines(lines []string, numbers ...[]int) []string {
	var all []int
	for _, n := range numbers {
		all = append(all, n...)
	}
	slices.Sort(all)
	raw := make([]string, 0, len(all))
	for _, n := range slices.Compact(all) {
		if n > 0 && n <= len(lines) {
			raw = append(raw, strings.TrimSpace(lines[n-1]))
		}
	}
	return raw
}

// withHeaders adds what a script's headers contribute to a source read from native directives.
//   - Job control from the headers joins the directives'. A field named in both is an error naming both.
//   - When no directive set a resource, the resource headers give the resources. The other directives still pass through to the job.
//   - When a directive set one, a resource header is ignored with a warning naming its line, and a conditional one is refused.
//   - A script whose directives did not parse, and a submit description file, are returned as read.
func withHeaders(path string, parsed *ParsedScript, err error, h jobHeaders) (*ParsedScript, error) {
	if err != nil || parsed == nil || parsed.Specs == nil || parsed.Specs.Spec == nil || strings.HasSuffix(path, ".sub") {
		return parsed, err
	}
	specs := parsed.Specs
	if err := mergeJobControl(path, parsed, h.request.Control); err != nil {
		return nil, err
	}
	written := h.request.Resources.Written()
	if specs.NativeResources {
		if err := refuseConditionalBesideNative(path, parsed, written); err != nil {
			return nil, err
		}
		warnIgnoredResourceHeaders(path, parsed, written)
		return parsed, nil
	}
	if len(written) == 0 {
		return parsed, nil
	}
	chosen, err := h.request.Resources.Choose(h.subjects)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidHeader, path, err)
	}
	if len(chosen.Lines) == 0 {
		return parsed, nil
	}
	lines, err := readFileLines(path)
	if err != nil {
		return nil, err
	}
	spec := headerSpec(resourcesOf(chosen))
	specs.Spec = &spec
	specs.Conditions = chosen.Conditions
	specs.RawFlags = append(specs.RawFlags, headerRawLines(lines, chosenLines(chosen))...)
	parsed.FromHeaders = true
	return parsed, nil
}

// nativeFlagNames lists, per scheduler, the directive flags that set each job control field.
var nativeFlagNames = map[SchedulerType]struct {
	prefix string
	flags  map[string][]string
}{
	SchedulerSLURM: {"#SBATCH", map[string][]string{"#NAME": {"--job-name", "-J"}, "#OUTPUT": {"--output", "-o"}, "#ERROR": {"--error", "-e"}, "#PARTITION": {"--partition", "-p"}, "#ACCOUNT": {"--account", "-A"}}},
	SchedulerPBS:   {"#PBS", map[string][]string{"#NAME": {"-N"}, "#OUTPUT": {"-o"}, "#ERROR": {"-e"}, "#PARTITION": {"-q"}, "#ACCOUNT": {"-A"}}},
	SchedulerLSF:   {"#BSUB", map[string][]string{"#NAME": {"-J"}, "#OUTPUT": {"-o"}, "#ERROR": {"-e"}, "#PARTITION": {"-q"}, "#ACCOUNT": {"-P"}}},
}

// nativeFlagText is the directive that set a job control field, as written, or a plain description when it cannot be found.
func nativeFlagText(parsed *ParsedScript, key string) string {
	names, ok := nativeFlagNames[parsed.ScriptType]
	if !ok {
		return "a native directive"
	}
	for _, flag := range parsed.Specs.RawFlags {
		if flagMatches(flag, names.flags[key]...) {
			return names.prefix + " " + flag
		}
	}
	return "a native directive"
}

// mergeJobControl copies the job control the headers name into the specs.
//   - A field a directive already set, and a header names too, is an error naming both lines.
func mergeJobControl(path string, parsed *ParsedScript, h jobrequest.Control) error {
	c := &parsed.Specs.Control
	for _, f := range []struct {
		key, what string
		native    *string
		header    string
		line      int
	}{
		{"#NAME", "job name", &c.JobName, string(h.Name.Value), h.Name.Line},
		{"#OUTPUT", "output path", &c.Stdout, string(h.Output.Text), h.Output.Line},
		{"#ERROR", "error path", &c.Stderr, string(h.Error.Text), h.Error.Line},
		{"#PARTITION", "partition", &c.Partition, string(h.Partition.Value), h.Partition.Line},
		{"#ACCOUNT", "account", &c.Account, string(h.Account.Value), h.Account.Line},
	} {
		if f.header == "" {
			continue
		}
		if *f.native != "" {
			return fmt.Errorf("%w: %s: %s on line %d and %s both set the %s; keep one",
				ErrInvalidHeader, path, f.key, f.line, nativeFlagText(parsed, f.key), f.what)
		}
		*f.native = f.header
	}
	return nil
}

// refuseConditionalBesideNative refuses a conditional resource header in a script whose directives set resources.
//   - Ignoring the header would make its condition do nothing without saying so.
func refuseConditionalBesideNative(path string, parsed *ParsedScript, written []jobrequest.Written) error {
	for _, w := range written {
		if w.Conditional {
			return fmt.Errorf("%w: %s: %s on line %d has a condition, but the %s directives set resources; move the resources into the headers",
				ErrInvalidHeader, path, w.Key, w.Line, parsed.ScriptType)
		}
	}
	return nil
}

var warnedHeaders sync.Map

// warnIgnoredResourceHeaders warns once per script that its resource headers are ignored beside directives that set resources.
func warnIgnoredResourceHeaders(path string, parsed *ParsedScript, written []jobrequest.Written) {
	if len(written) == 0 {
		return
	}
	if _, seen := warnedHeaders.LoadOrStore(path, true); seen {
		return
	}
	ignored := make([]string, len(written))
	for i, w := range written {
		ignored[i] = fmt.Sprintf("%s on line %d", w.Key, w.Line)
	}
	utils.PrintWarning("%s: ignoring %s; the %s directives set resources", path, strings.Join(ignored, ", "), parsed.ScriptType)
}

// headerSource names the #KEY: headers in a note.
const headerSource = "#KEY: headers"

var notedSources sync.Map

// noteIgnoredSources prints one note when a script holds directives of a scheduler other than the one that was read.
//   - The sources read are the native directives of the script's scheduler, the #KEY: headers, or both.
//   - It returns parsed and err unchanged, so a caller returns it in one step.
func noteIgnoredSources(path string, parsed *ParsedScript, err error) (*ParsedScript, error) {
	if err != nil || parsed == nil || strings.HasSuffix(path, ".sub") {
		return parsed, err
	}
	if _, seen := notedSources.LoadOrStore(path, true); seen {
		return parsed, nil
	}
	lines, readErr := readFileLines(path)
	if readErr != nil {
		return parsed, nil
	}
	lines = lines[:utils.HeaderEnd(lines)]

	var read []string
	if parsed.Native {
		read = append(read, fmt.Sprintf("%s directives", parsed.ScriptType))
	}
	if parsed.FromHeaders {
		read = append(read, headerSource)
	}
	first := map[string]int{}
	for i, line := range lines {
		line = strings.TrimSpace(line)
		for prefix, label := range map[string]string{"#SBATCH": "SLURM directives", "#PBS": "PBS directives", "#BSUB": "LSF directives"} {
			if strings.HasPrefix(line, prefix) && first[label] == 0 {
				first[label] = i + 1
			}
		}
	}
	var ignored []string
	for _, label := range []string{"SLURM directives", "PBS directives", "LSF directives"} {
		if line := first[label]; line > 0 && !slices.Contains(read, label) {
			ignored = append(ignored, fmt.Sprintf("%s on line %d", label, line))
		}
	}
	if len(ignored) > 0 {
		utils.PrintNote("%s: reading the %s; ignoring the %s", path, strings.Join(read, " and "), strings.Join(ignored, ", "))
	}
	return parsed, nil
}

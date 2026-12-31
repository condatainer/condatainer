// Package scheduler finds the job scheduler of this machine, reads what a script asks of one, and shows jobs and partitions.
package scheduler

import (
	"bytes"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// JobKind is the scheduler whose job this process runs in, or nil outside a job.
//   - It is read from the job's variables, so it is known in a container and on a node that have no scheduler command.
//   - The active scheduler comes first when the variables of several are set.
func JobKind() *model.Kind {
	if s := ActiveScheduler(); s != nil && s.Kind().InsideJob() {
		return s.Kind()
	}
	for _, k := range kinds {
		if k.InsideJob() {
			return k
		}
	}
	return nil
}

// CurrentJobID is the ID of the job this process runs in, the one Submit returned, or "" outside a job.
func CurrentJobID() string {
	if k := JobKind(); k != nil {
		return k.JobID()
	}
	return ""
}

// ParsedScript contains the normalized specs and detected script type
type ParsedScript struct {
	Specs       *model.ScriptSpecs  // Normalized scheduler specifications
	ScriptType  model.SchedulerType // Detected scheduler type from script directives
	FromHeaders bool                // The resources came from #KEY: headers
	Native      bool                // Native directives were read
}

// parseScriptAny reads the resources a script asks for from one source, and its job control from both.
//   - The resources come from the first source that sets one: the current scheduler's directives, then the #KEY: resource headers, then another scheduler's directives.
//   - A native directive that sets no resource, such as --nodelist, does not hide the headers. It passes through to the job.
//   - Job control (name, output, error, partition, account) is read from the directives and the headers. A field named in both is an error.
//   - A resource header beside a native directive that sets a resource is ignored with a warning, and a conditional one is refused.
//   - A source passed over prints one note.
//   - A script written for one scheduler can run on another.
func parseScriptAny(scriptPath string, lines []string, headers jobHeaders) (*ParsedScript, error) {
	currentType := HostType()
	if current := KindOf(currentType); current != nil {
		if parsed, err := parseNativeScript(scriptPath, lines, current); err != nil || parsed != nil {
			parsed, err = withHeaders(scriptPath, lines, parsed, err, headers)
			return noteIgnoredSources(scriptPath, lines, parsed, err)
		}
	}
	if parsed, err := parseHeaderScript(scriptPath, lines, currentType, headers); err != nil || parsed != nil {
		return noteIgnoredSources(scriptPath, lines, parsed, err)
	}
	for _, k := range kinds {
		if k.Type == currentType {
			continue
		}
		if parsed, err := parseNativeScript(scriptPath, lines, k); err != nil || parsed != nil {
			parsed, err = withHeaders(scriptPath, lines, parsed, err, headers)
			return noteIgnoredSources(scriptPath, lines, parsed, err)
		}
	}

	// No scheduler directives found in any format
	return nil, nil
}

// parseNativeScript reads the directives written for one scheduler, or returns nil when the script has none.
func parseNativeScript(scriptPath string, lines []string, k *model.Kind) (*ParsedScript, error) {
	if !strings.HasSuffix(scriptPath, k.ReadExt) {
		return nil, nil
	}
	specs, err := k.Read(scriptPath, lines, hostFor(k))
	if err != nil {
		return nil, err
	}
	if specs != nil && model.HasSchedulerSpecs(specs) {
		return &ParsedScript{Specs: specs, ScriptType: k.Type, Native: true}, nil
	}
	return nil, nil
}

// ReadScriptSpecsFor reads a script's scheduler specs, translating from whichever scheduler wrote it.
//   - request is the script's job headers, as its kind's reader decoded them. A conditional header chooses its line by the slots subjects binds.
//   - The result is never nil.
//   - A different script scheduler gives a warning, not an error.
//   - Without directives or headers HasDirectives is false and Spec holds GetSpecDefaults().
//   - HasDirectives and IsUnparsed tell the three states apart.
func ReadScriptSpecsFor(scriptPath string, request jobrequest.Request, subjects jobrequest.Subjects) (*model.ScriptSpecs, error) {
	return readScriptSpecs(scriptPath, jobHeaders{request: request, subjects: subjects})
}

// ReadScriptSpecsText is ReadScriptSpecsFor on a script held in memory. name stands for it in messages.
func ReadScriptSpecsText(name string, text []byte, request jobrequest.Request, subjects jobrequest.Subjects) (*model.ScriptSpecs, error) {
	lines, err := directive.ScanLines(bytes.NewReader(text))
	if err != nil {
		return nil, err
	}
	return specsOfLines(name, lines, jobHeaders{request: request, subjects: subjects})
}

func readScriptSpecs(scriptPath string, headers jobHeaders) (*model.ScriptSpecs, error) {
	lines, err := directive.ReadLines(scriptPath)
	if err != nil {
		return nil, err
	}
	return specsOfLines(scriptPath, lines, headers)
}

func specsOfLines(scriptPath string, lines []string, headers jobHeaders) (*model.ScriptSpecs, error) {
	parsed, err := parseScriptAny(scriptPath, lines, headers)
	if err != nil {
		return nil, err
	}

	// No scheduler directives found — return a default spec with HasDirectives=false.
	// Callers must check HasDirectives (not nil) to distinguish from a parsed spec.
	if parsed == nil {
		d := model.GetSpecDefaults()
		d.Nodes = 1 // single-node default for local scripts
		return &model.ScriptSpecs{
			ScriptPath:    scriptPath,
			HasDirectives: false,
			Spec:          &d,
		}, nil
	}

	// Carry the original scheduler type forward so callers can inspect it.
	parsed.Specs.ScriptType = parsed.ScriptType

	// Check for scheduler mismatch
	if hostType := HostType(); hostType != model.SchedulerUnknown && parsed.ScriptType != hostType {
		// Clear RemainingFlags on cross-scheduler translation:
		// scheduler-specific unrecognized flags cannot be translated.
		// RawFlags is the immutable audit log — never cleared.
		parsed.Specs.RemainingFlags = nil
		// Clear Partition: the original partition name is scheduler-specific
		// and cannot be translated to the host scheduler's partition names.
		parsed.Specs.Control.Partition = ""
		// Clear Account: the original account name is scheduler-specific
		// and cannot be translated to the host scheduler's account names.
		parsed.Specs.Control.Account = ""
		// Clear ExcludeNodes: node names are cluster-specific too.
		parsed.Specs.Control.ExcludeNodes = nil
	}

	return parsed.Specs, nil
}

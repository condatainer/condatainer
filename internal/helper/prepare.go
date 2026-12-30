package helper

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/restore"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
)

// Preparation is what the job installs before it runs the helper.
type Preparation struct {
	// Base is the base image to create, or "".
	Base string
	// Root is the project that pins Pins.
	Root string
	// Pins are the lock keys of the pinned overlays to restore.
	Pins []string
	// Overlays are the names to create.
	Overlays []string
}

// ErrNotPreparable refuses a launch that lacks overlays its job may not install: data overlays, and builds that run as a job or ask for input.
type ErrNotPreparable struct {
	// Overlays are those, each with why.
	Overlays []string
	// Commands install what the launch lacks, to run first.
	Commands []string
}

func (e *ErrNotPreparable) Error() string {
	return fmt.Sprintf("a helper start cannot install:\n  %s\nInstall first with:\n  %s",
		strings.Join(e.Overlays, "\n  "), strings.Join(e.Commands, "\n  "))
}

// restorable adds the pins behind name that are not on this machine, and returns what `exec -o` takes for them in the job, or "" when name lacks no pin.
//   - A pin no restore can supply is the error.
func (p *Preparation) restorable(ctx context.Context, standing *project.Standing, cwd, name string) (string, error) {
	pins, err := standing.Absent(ctx, cwd, []string{name}, "")
	if err != nil {
		return "", err
	}
	pins = slices.DeleteFunc(pins, func(key string) bool { return key == lock.BaseKey })
	if len(pins) == 0 {
		return "", nil
	}
	p.addPins(standing.Root, pins...)
	if path, ok := strings.CutPrefix(pins[0], lock.PathPrefix); ok {
		return filepath.Join(standing.Root, filepath.FromSlash(path)), nil
	}
	return pins[0], nil
}

func (p *Preparation) addPins(root string, pins ...string) {
	p.Root = root
	for _, pin := range pins {
		if !slices.Contains(p.Pins, pin) {
			p.Pins = append(p.Pins, pin)
		}
	}
}

func (p *Preparation) addOverlay(name string) {
	if !slices.Contains(p.Overlays, name) {
		p.Overlays = append(p.Overlays, name)
	}
}

// optionalOverlays is ResolveOptionalOverlays where a pinned overlay absent here is restored by the job.
func (p *Preparation) optionalOverlays(ctx context.Context, cwd string, names []string, noProject bool) ([]OptionalMount, error) {
	standing, err := standingFor(cwd, noProject)
	if err != nil {
		return nil, err
	}
	if standing == nil {
		return ResolveOptionalOverlays(ctx, cwd, names, noProject)
	}
	out := make([]OptionalMount, len(names))
	var rest []int
	var asked []string
	for i, name := range names {
		out[i] = OptionalMount{Name: name}
		if out[i].Path, err = p.restorable(ctx, standing, cwd, name); err != nil {
			return nil, err
		}
		if out[i].Path == "" {
			rest, asked = append(rest, i), append(asked, name)
		}
	}
	found, err := ResolveOptionalOverlays(ctx, cwd, asked, noProject)
	if err != nil {
		return nil, err
	}
	for k, i := range rest {
		out[i] = found[k]
	}
	return out, nil
}

// standingFor is the project a launch at cwd follows, or nil.
func standingFor(cwd string, noProject bool) (*project.Standing, error) {
	if noProject {
		return nil, nil
	}
	return project.StandingAt(cwd)
}

// prepareRoot adds the container root when it is missing: a pin to restore, or else the default base image to create.
//   - The job's exec takes the root from the project cwd stands in, else the default. With noProject it is the default.
func prepareRoot(ctx context.Context, cwd string, noProject bool, prep *Preparation) error {
	standing, err := standingFor(cwd, noProject)
	if err != nil {
		return err
	}
	if standing != nil {
		if _, pinned := standing.Lock.Pins[lock.BaseKey]; pinned {
			pins, err := standing.Absent(ctx, cwd, nil, "")
			if err != nil {
				return err
			}
			prep.addPins(standing.Root, pins...)
			return nil
		}
	}
	if _, err := config.GetBaseImage(); err != nil {
		if config.BaseRecipeName() == "" {
			return err
		}
		prep.Base = config.BaseRecipeName()
	}
	return nil
}

// prepareEnv adds the pinned env.sqf of envImg when it is not on this machine, and reports that it did.
func prepareEnv(ctx context.Context, cwd, envImg string, noProject bool, prep *Preparation) (bool, error) {
	standing, err := standingFor(cwd, noProject)
	if err != nil || standing == nil || envImg == "" {
		return false, err
	}
	pins, err := standing.Absent(ctx, cwd, nil, envImg)
	if err != nil {
		return false, err
	}
	pins = slices.DeleteFunc(pins, func(key string) bool { return key == lock.BaseKey })
	prep.addPins(standing.Root, pins...)
	return len(pins) > 0, nil
}

// check refuses a preparation the job may not make. It plans each install and changes nothing.
func (p *Preparation) check(ctx context.Context) error {
	refusal := &ErrNotPreparable{}
	if len(p.Pins) > 0 {
		blocked, err := blockedPins(ctx, p.Root, p.Pins)
		if err != nil {
			return err
		}
		if len(blocked) > 0 {
			refusal.Overlays = blocked
			refusal.Commands = []string{"condatainer project restore " + strings.Join(p.Pins, " ")}
		}
	}
	names := p.Overlays
	if p.Base != "" {
		names = append([]string{p.Base}, names...)
	}
	if len(names) > 0 {
		blocked, err := blockedBuilds(ctx, names)
		if err != nil {
			return err
		}
		if len(blocked) > 0 {
			refusal.Overlays = append(refusal.Overlays, blocked...)
			refusal.Commands = append(refusal.Commands, "condatainer create "+strings.Join(names, " "))
		}
	}
	if len(refusal.Overlays) > 0 {
		return refusal
	}
	return nil
}

// jobBlock is why the job may not install an overlay, or "".
func jobBlock(kind artifact.Type, inJob, asks bool) string {
	switch {
	case kind == artifact.TypeData:
		return "a data overlay"
	case inJob:
		return "built by a scheduler job"
	case asks:
		return "its build asks for input"
	}
	return ""
}

// blockedBuilds lists what creating names would install that the job may not.
func blockedBuilds(ctx context.Context, names []string) ([]string, error) {
	ctx = build.PlanOnly(ctx)
	imagesDir, err := config.GetWritableImagesDir()
	if err != nil {
		return nil, err
	}
	objects := make([]*build.BuildObject, len(names))
	for i, name := range names {
		if objects[i], err = build.NewBuildObject(ctx, name, false, imagesDir, false); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	graph, err := build.NewBuildGraph(ctx, objects, imagesDir, scheduler.Enabled(), false)
	if err != nil {
		return nil, err
	}
	var blocked []string
	for _, step := range graph.Plan() {
		if why := jobBlock(step.Type, step.InJob, step.RequiresInput); why != "" && !step.Installed {
			blocked = append(blocked, step.Name+": "+why)
		}
	}
	return blocked, nil
}

// blockedPins lists what restoring pins of the project at root would install that the job may not.
func blockedPins(ctx context.Context, root string, pins []string) ([]string, error) {
	current, err := lock.Load(root)
	if err != nil {
		return nil, err
	}
	opts := restore.Options{Pins: pins, SubmitJobs: scheduler.Enabled()}
	plan := restore.Compute(root, current, opts)
	restore.MarkJobs(ctx, root, plan, opts)
	verified, _ := lock.Verify(root, current)
	var blocked []string
	for _, step := range plan.Steps {
		entry, ok := verified.Entries[step.Artifact]
		if !ok || step.Action == restore.ActionAdopt || step.Skipped() {
			continue
		}
		if why := jobBlock(entry.Manifest.Type, step.InJob, step.RequiresInput); why != "" {
			blocked = append(blocked, step.Name+": "+why)
		}
	}
	return blocked, nil
}

// jobLine is a shell line that runs exe with args.
func jobLine(exe string, args ...string) string {
	words := []string{utils.ShellWord(exe)}
	for _, a := range args {
		words = append(words, utils.ShellWord(a))
	}
	return strings.Join(words, " ")
}

// JobStep is one command the job runs before the helper.
type JobStep struct {
	// Doing is what the job card says while Line runs, and names the step when it fails. Text between backticks is shown as code.
	Doing string
	// Line is the shell line.
	Line string
}

// steps install what p holds, in order: the base image, the pins, then each overlay.
//   - Each waits for another run that installs the same overlay, and submits no job.
func (p *Preparation) steps(exe string, noProject bool) []JobStep {
	var steps []JobStep
	create := func(name, count string) {
		args := []string{"create", "--wait", "--no-submit"}
		if noProject {
			args = append(args, "--no-project")
		}
		steps = append(steps, JobStep{"Installing `" + name + "`" + count, jobLine(exe, append(args, name)...)})
	}
	if p.Base != "" {
		create(p.Base, "")
	}
	if len(p.Pins) > 0 {
		args := []string{"project", "restore", "--project", p.Root, "--wait", "--no-submit", "--"}
		steps = append(steps, JobStep{"Restoring `" + strings.Join(p.Pins, "`, `") + "`", jobLine(exe, append(args, p.Pins...)...)})
	}
	for i, name := range p.Overlays {
		count := ""
		if len(p.Overlays) > 1 {
			count = fmt.Sprintf(" (%d of %d)", i+1, len(p.Overlays))
		}
		create(name, count)
	}
	return steps
}

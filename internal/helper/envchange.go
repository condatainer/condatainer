package helper

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
)

// EnvChange is what the job does to its environment overlay before the helper starts.
type EnvChange struct {
	// Create makes a new overlay of SizeMB.
	Create bool
	// SizeMB is the size to create, or to resize to. 0 keeps the size.
	SizeMB int
	// Packages are the conda packages a new overlay starts with, or that are added.
	Packages []string
}

// check refuses a change the job could not make to the overlay at envImg.
func (c *EnvChange) check(envImg string) error {
	if !utils.IsImg(envImg) {
		return errors.New("an environment change needs a writable overlay (.img)")
	}
	switch {
	case c.Create && utils.FileExists(envImg):
		return fmt.Errorf("%s already exists", envImg)
	case c.Create && c.SizeMB <= 0:
		return errors.New("a new environment overlay needs a size")
	case !c.Create && !utils.FileExists(envImg):
		return fmt.Errorf("%s does not exist", envImg)
	case !c.Create && c.SizeMB <= 0 && len(c.Packages) == 0:
		return errors.New("the environment change is empty")
	}
	for _, pkg := range c.Packages {
		if _, err := conda.MatchSpecPackage(pkg); err != nil || strings.HasPrefix(pkg, "-") {
			return fmt.Errorf("invalid package %q", pkg)
		}
	}
	return nil
}

// installs reports whether the change installs a package of that name.
func (c *EnvChange) installs(name string) bool {
	return c != nil && slices.ContainsFunc(c.Packages, func(spec string) bool {
		got, err := conda.MatchSpecPackage(spec)
		return err == nil && strings.EqualFold(got, name)
	})
}

// unmet is the refusal left of err once the change is made: nil when it installs every package the helper lacks.
//   - A package the change names counts as met. Its version is not checked.
func (c *EnvChange) unmet(err error) error {
	var lacking *ErrMissingPackages
	if c == nil || !errors.As(err, &lacking) {
		return err
	}
	for _, st := range lacking.Statuses {
		if st.State != PackageOK && !c.installs(st.Package.Name) {
			return err
		}
	}
	return nil
}

// envSteps make the environment change of opts and add vars to the .env of its overlay, which the job runs before the helper.
//   - A new overlay has the pin=true packages of pkgs pinned.
//   - A .env that cannot be written does not stop the job.
//   - With NoProject a new overlay is created empty and filled by exec, which can ignore the project.
//   - The job may run again, so a create is skipped when the file is there, and its packages are installed into it instead.
func envSteps(exe string, opts RunOptions, pkgs []helperscript.Package, vars []meta.EnvVar) []JobStep {
	c := opts.EnvChange
	if c == nil {
		c = &EnvChange{}
	}
	if opts.EnvImg == "" {
		return nil
	}
	img := filepath.Clean(opts.EnvImg)
	line := func(args ...string) string { return jobLine(exe, args...) }
	inside := func(command ...string) string {
		args := []string{"exec"}
		if opts.NoProject {
			args = append(args, "--no-project")
		}
		return line(append(append(args, "-w", "-o", img, "--"), command...)...)
	}
	add := append([]string{container.BoundExecPath, "env", "install", "-y"}, c.Packages...)
	size := fmt.Sprintf("%dM", c.SizeMB)

	name := "`" + filepath.Base(img) + "`"
	var steps []JobStep
	step := func(doing, line string) { steps = append(steps, JobStep{doing, line}) }
	setVars := func() {
		if len(vars) == 0 {
			return
		}
		args := []string{"_helper", "env-add", img}
		for _, v := range vars {
			args = append(args, notation.FormatAssignment(v.Key, v.Value, v.Note))
		}
		step("Setting the variables of "+name, jobLine("sh", "-c", line(args...)+" || true"))
	}
	switch {
	case c.Create:
		doing := "Creating " + name
		if len(c.Packages) > 0 {
			doing += " and installing packages"
		}
		create := []string{"overlay", "create", img, "-s", size, "-p", "small"}
		withPackages := len(c.Packages) > 0 && !opts.NoProject
		if withPackages {
			create = append(append(create, "--"), c.Packages...)
		}
		there := "[ -e " + utils.ShellWord(img) + " ]"
		script := there + " || exec " + line(create...)
		if withPackages {
			script = "if " + there + "; then exec " + inside(add...) + "; else exec " + line(create...) + "; fi"
		}
		step(doing, jobLine("sh", "-c", script))
		setVars()
		if len(c.Packages) > 0 && opts.NoProject {
			step("Installing packages into "+name, inside(add...))
		}
		if pin := PinCommand(pkgs); pin != "" {
			step("Pinning packages in "+name, inside("bash", "-c", pin))
		}
	default:
		if c.SizeMB > 0 {
			step("Resizing "+name, line("overlay", "resize", img, "-s", size))
		}
		setVars()
		if len(c.Packages) > 0 {
			step("Installing packages into "+name, inside(add...))
		}
	}
	return steps
}

// helperUsingEnv is a queued or running helper of this user with the environment overlay at envImg, or nil.
func helperUsingEnv(envImg string) *HelperRun {
	running, _ := RunningHelpers("")
	for _, r := range running {
		path := r.EnvOverlay
		if path != "" && !filepath.IsAbs(path) {
			path = filepath.Join(r.CWD, path)
		}
		if path != "" && filepath.Clean(path) == filepath.Clean(envImg) {
			return r
		}
	}
	return nil
}

package helper

import (
	"testing"

	"github.com/condatainer/condatainer/internal/helper/helperscript"
)

// Installing a package keeps its channel, and pinning runs one command per pinned package.
func TestPackageInstallAndPin(t *testing.T) {
	r := helperscript.Package{Spec: "conda-forge::r-base", Name: "r-base", Pin: true}
	if got := InstallSpec(r, "4.4.3"); got != "conda-forge::r-base=4.4.3" {
		t.Errorf("spec = %q", got)
	}
	if got := InstallSpec(r, ""); got != "conda-forge::r-base" {
		t.Errorf("no version = %q", got)
	}
	py := helperscript.Package{Spec: "python", Name: "python", Pin: true}
	if got := PinCommand([]helperscript.Package{r, {Spec: "jupyterlab", Name: "jupyterlab"}, py}); got != "mm pin add r-base && mm pin add python" {
		t.Errorf("pin = %q", got)
	}
	if !NeedsVersion(helperscript.Package{Min: "3"}) || NeedsVersion(helperscript.Package{Spec: "x"}) {
		t.Error("a range needs a version chosen, a bare name does not")
	}
}

package helper

import (
	"testing"

	"github.com/condatainer/condatainer/internal/helper/helperscript"
)

// Pinning runs one command per pinned package.
func TestPinCommand(t *testing.T) {
	r := helperscript.Package{Spec: "conda-forge::r-base", Name: "r-base", Pin: true}
	py := helperscript.Package{Spec: "python", Name: "python", Pin: true}
	if got := PinCommand([]helperscript.Package{r, {Spec: "jupyterlab", Name: "jupyterlab"}, py}); got != "mm pin add r-base && mm pin add python" {
		t.Errorf("pin = %q", got)
	}
}

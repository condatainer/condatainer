package mount

import (
	"embed"
	"io/fs"
)

//go:embed examples
var examples embed.FS

// Examples holds the examples of the headers run scripts and helpers share, under examples/.
func Examples() fs.FS { return examples }

// RunHeader is the part of a run script's header that says what it mounts. A run script's header struct embeds it, and one decode fills it.
type RunHeader struct {
	Deps  []RunDep   `key:"#DEP" doc:"An overlay the script mounts. Overlays mount in the order written, and a later one is on top."`
	Slots []RunLine  `key:"#SLOT" doc:"A place for an overlay that '--slot' can change. It mounts where its line is among the '#DEP:' lines."`
	Binds []BindLine `key:"#BIND" doc:"A host path to make available in the container, as 'host[:container[:ro|rw]]'. The container path is absolute. A '$VAR' is filled in where the container starts."`
}

// HelperHeader is the part of a helper's header that says what it mounts. Its #DEP: takes optional=true, and its #SLOT: takes optional=true where a run script's takes group=.
type HelperHeader struct {
	Deps  []HelperDep  `key:"#DEP" doc:"An overlay the helper mounts. Overlays mount in the order written, and a later one is on top. A missing one is installed before the job starts."`
	Slots []HelperLine `key:"#SLOT" doc:"A place for an overlay that '--slot' can change. It mounts where its line is among the '#DEP:' lines."`
	Binds []BindLine   `key:"#BIND" doc:"A host path to make available in the container, as 'host[:container[:ro|rw]]'. The container path is absolute. A '$VAR' is filled in where the container starts. A host folder under '$CNT_HELPER_STATE_DIR/' or '$CNT_HELPER_TMPDIR/' is created."`
}

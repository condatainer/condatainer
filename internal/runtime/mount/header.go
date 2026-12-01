package mount

// RunHeader is the part of a run script's header that says what it mounts. A run script's header struct embeds it, and one decode fills it.
type RunHeader struct {
	Deps  []RunDep   `key:"#DEP"`
	Slots []RunLine  `key:"#SLOT"`
	Binds []BindLine `key:"#BIND"`
}

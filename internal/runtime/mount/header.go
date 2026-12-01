package mount

// RunHeader is the part of a run script's header that says what it mounts. A run script's header struct embeds it, and one decode fills it.
type RunHeader struct {
	Deps  []RunDep   `key:"#DEP"`
	Slots []RunLine  `key:"#SLOT"`
	Binds []BindLine `key:"#BIND"`
}

// HelperHeader is the part of a helper's header that says what it mounts. Its #DEP: takes optional=true, and its #SLOT: optional=true and a required desc=.
type HelperHeader struct {
	Deps  []HelperDep  `key:"#DEP"`
	Slots []HelperLine `key:"#SLOT"`
	Binds []BindLine   `key:"#BIND"`
}

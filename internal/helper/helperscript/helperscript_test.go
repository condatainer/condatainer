package helperscript

import (
	"errors"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/notation"
	"slices"
	"strings"
	"testing"
)

const rstudioScript = `#!/bin/bash
#DESC: RStudio Server
#DEP: ubuntu24/build-essential optional=true
#SLOT: r choices=r/4.5.1,r/4.4.3 desc='R version'
#BIND: $HOME/.config/rstudio:/root/.config/rstudio
#NCPU: 4
#MEM: 16G
#TIME: 8h
#PARAM: auth default=github values=github,microsoft desc='Authentication provider'
#PARAM: password optional=true desc='Login password'
#ENV_PACKAGE: conda-forge::r-base prompt='R version' pin=true
#ENV_PACKAGE: jupyterlab min=3
#ENV_VAR: R_LIBS_USER value=/cnt_pkg/R/%v desc='R packages'
#SINGLETON:
#AUTOUPDATE: r source=cnt

rserver --www-port "$CNT_HELPER_PORT"
#PARAM: after desc=later
`

// A helper header reads every header a helper declares, accepts the updater's, and ignores a line after the first command.
func TestParseReadsAHelper(t *testing.T) {
	h, err := Parse("rstudio", []byte(rstudioScript))
	if err != nil {
		t.Fatal(err)
	}
	if h.Desc != "RStudio Server" || !h.Singleton || !h.EnvRequired {
		t.Errorf("header = %+v", h)
	}
	if len(h.Deps) != 1 || !h.Deps[0].Optional || h.Deps[0].String() != "ubuntu24/build-essential" {
		t.Errorf("deps = %+v, want the optional dependency", h.Deps)
	}
	if len(h.Slots) != 1 || h.Slots[0].Desc != "R version" || h.Slots[0].Default != "" {
		t.Errorf("slots = %+v", h.Slots)
	}
	if !slices.Equal(h.Binds, []string{"$HOME/.config/rstudio:/root/.config/rstudio"}) {
		t.Errorf("binds = %v", h.Binds)
	}
	if r := h.Resources; r.Ncpu.Line != 6 || r.Mem.Line != 7 || r.Time.Line != 8 || r.Gpu.Line != 0 {
		t.Errorf("resources = %+v", r)
	}
	if len(h.Params) != 2 {
		t.Fatalf("params = %+v, want the two before the first command", h.Params)
	}
	auth, password := h.Params[0], h.Params[1]
	if auth.Name != "auth" || auth.Default != "github" || !slices.Equal(auth.Values, []string{"github", "microsoft"}) || auth.Required() {
		t.Errorf("auth = %+v", auth)
	}
	if !password.Optional || password.Values != nil || password.Required() {
		t.Errorf("password = %+v", password)
	}
	want := []Package{
		{Spec: "conda-forge::r-base", Name: "r-base", Prompt: "R version", Pin: true, Line: 11},
		{Spec: "jupyterlab", Name: "jupyterlab", Min: "3", Line: 12},
	}
	if !slices.Equal(h.Packages, want) {
		t.Errorf("packages = %+v, want %+v", h.Packages, want)
	}
	if want := []meta.EnvVar{{Key: "R_LIBS_USER", Value: "/cnt_pkg/R/%v", Note: "R packages"}}; !slices.Equal(h.EnvVars, want) {
		t.Errorf("variables = %+v, want %+v", h.EnvVars, want)
	}
}

// A parameter with neither default= nor optional=true must be given.
func TestParamWithNoDefaultIsRequired(t *testing.T) {
	h, err := Parse("h", []byte("#PARAM: token desc=Token\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !h.Params[0].Required() {
		t.Errorf("param = %+v, want required", h.Params[0])
	}
}

// A package's range admits min= and up, and max= with its own family, as a #DEP: range does.
func TestPackageAdmits(t *testing.T) {
	p := Package{Min: "3", Max: "4"}
	for version, want := range map[string]bool{"2.3": false, "3.0.1": true, "4.2.5": true, "5.0": false} {
		if p.Admits(version) != want {
			t.Errorf("Admits(%s) = %v, want %v", version, !want, want)
		}
	}
	if !(Package{}).Admits("1.0") {
		t.Error("a package with no range admits every version")
	}
}

// A package whose versions start with letters takes min= and max= with the same letters.
func TestPackageAdmitsLetteredVersions(t *testing.T) {
	h, err := Parse("h", []byte("#ENV_PACKAGE: fermi2 min=r190 max=r204\n"))
	if err != nil {
		t.Fatal(err)
	}
	p := h.Packages[0]
	for version, want := range map[string]bool{"r170": false, "r190": true, "r204": true, "r204.5": true, "r205": false, "r1000": false, "204": false, "v204": false} {
		if p.Admits(version) != want {
			t.Errorf("Admits(%s) = %v, want %v", version, !want, want)
		}
	}
}

// #ENV_REQUIRED: alone asks for a writable environment overlay, and nothing at all asks for none.
func TestEnvRequired(t *testing.T) {
	for text, want := range map[string]bool{
		"#ENV_REQUIRED:\n":                       true,
		"#ENV_PACKAGE: python\n#ENV_REQUIRED:\n": true,
		"#ENV_VAR: X value=1\n":                  false,
		"#DESC: x\n":                             false,
	} {
		h, err := Parse("h", []byte(text))
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		if h.EnvRequired != want {
			t.Errorf("%q: EnvRequired = %v, want %v", text, h.EnvRequired, want)
		}
	}
}

// What a helper header refuses names the script and the line.
func TestParseRefuses(t *testing.T) {
	for text, want := range map[string]string{
		"#NCPU: 4 slot.r=r/4.5.1":                                 "1: #NCPU",
		"#DEP: r/{POSIT_R}":                                       "1: #DEP",
		"#PARAM: auth":                                            "desc= is required",
		"#PARAM: _auth desc=x":                                    "not a parameter name",
		"#PARAM: 1x desc=x":                                       "not a parameter name",
		"#PARAM: auth values=a,b,* desc=x":                        "takes no *",
		"#PARAM: auth sort=up desc=x":                             "sort= is the order of values=",
		"#PARAM: auth default=a optional=true desc=x":             "cannot have a default=",
		"#PARAM: auth default=c values=a,b desc=x":                "default=c is not one of values=",
		"#PARAM: auth export=1AUTH desc=x":                        "export=1AUTH is not a variable name",
		"#PARAM: auth export=CNT_AUTH desc=x":                     "CNT_AUTH is reserved for CondaTainer",
		"#PARAM: a export=X desc=x\n#PARAM: b export=X desc=y":    "$X is exported by line 1 too",
		"#PARAM: X desc=x\n#PARAM: b export=X desc=y":             "$X is exported by line 1 too",
		"#PARAM: auth desc=x\n#PARAM: auth desc=y":                "auth is declared on line 1 too",
		"#PARAM: CNT_PORT desc=x":                                 "CNT_PORT is reserved for CondaTainer",
		"#PARAM: NCPU desc=x":                                     "NCPU is reserved for CondaTainer",
		"#PARAM: SBATCH_ACCOUNT desc=x":                           "SBATCH_ACCOUNT is reserved for the scheduler",
		"#PARAM: APPTAINERENV_X desc=x":                           "APPTAINERENV_X is reserved for Apptainer",
		"#ENV_PACKAGE: python=3.11":                               "no version",
		"#ENV_PACKAGE: jupyterlab>=4":                             "no version",
		"#ENV_PACKAGE: python prompt=":                            "1: #ENV_PACKAGE",
		"#ENV_PACKAGE: fermi2 min=r204 max=r190":                  "is above max",
		"#ENV_PACKAGE: fermi2 min=190 max=r204":                   "different letters",
		"#ENV_PACKAGE: py thon":                                   "1: #ENV_PACKAGE",
		"#ENV_PACKAGE: python\n#ENV_PACKAGE: conda-forge::python": "python is declared on line 1 too",
		"#ENV_VAR: 1X value=a":                                    "not a variable name",
		"#ENV_VAR: PATH value=/x":                                 "PATH cannot be set",
		"#ENV_VAR: X desc=a":                                      "value= is required",
		"#ENV_VAR: X value=a\n#ENV_VAR: X value=b":                "X is set on line 1 too",
		"#ENV_REQUIRED: no":                                       "1: #ENV_REQUIRED",
		"#DEP: overlays/tool.sqf":                                 "a helper names overlays, and overlays/tool.sqf is a file",
		"#SLOT: r default=./r.sqf":                                "a helper names overlays, and ./r.sqf is a file",
		"#SLOT: r choices=r/4.5.1,env.img":                        "a helper names overlays, and env.img is a file",
	} {
		_, err := Parse("demo", []byte(text+"\n"))
		if err == nil || !strings.Contains(err.Error(), want) || !strings.HasPrefix(err.Error(), "Cannot parse demo:\n") {
			t.Errorf("%q: err = %v, want the script and %q", text, err, want)
		}
	}
}

// A header a helper does not read is skipped, so a helper written for a newer client still starts.
func TestParseSkipsAnUnknownHeader(t *testing.T) {
	h, err := Parse("h", []byte("#DESC: x\n#WRITABLE:\n#NEWER: thing opt=1\n#VALUE: R=4.5\n#SINGLETON:\n"))
	if err != nil {
		t.Fatal(err)
	}
	if h.Desc != "x" || !h.Singleton {
		t.Errorf("header = %+v, want the headers around the unknown ones read", h)
	}
}

// export= names the variable the script reads, so the name the user types can differ from it.
func TestParamExport(t *testing.T) {
	h, err := Parse("h", []byte("#PARAM: password optional=true export=PASSWORD desc=x\n#PARAM: auth desc=x\n"))
	if err != nil {
		t.Fatal(err)
	}
	if h.Params[0].Name != "password" || h.Params[0].Variable() != "PASSWORD" || h.Params[1].Variable() != "auth" {
		t.Errorf("params = %+v, want password exported as PASSWORD and auth as auth", h.Params)
	}
}

// Names a scheduler or the system sets outside a prefix are not reserved, since no list of them is complete. A name is the variable as written, so a lower-case name is no reserved variable.
func TestParamMayNameAnUnlistedVariable(t *testing.T) {
	for _, name := range []string{"OMP_NUM_THREADS", "NCPUS", "PATH", "cnt_port", "ncpu"} {
		if _, err := Parse("h", []byte("#PARAM: "+name+" desc=x\n")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A renamed or retired header is left to the decoder, which says what became of it.
func TestUnknownLeavesAnOldHeaderToTheDecoder(t *testing.T) {
	prev := oldNames
	oldNames = func() []string { return []string{"#OLD"} }
	t.Cleanup(func() { oldNames = prev })
	if got, _ := unknown([]byte("#OLD: a\n#NOPE: b\n")); !slices.Equal(got, []string{"#NOPE"}) {
		t.Errorf("unknown = %q", got)
	}
}

// A helper for a newer client keeps its description and minimum, so a list can still show it.
func TestParseKeepsTheDescriptionOfANewerHelper(t *testing.T) {
	old := lifecycle.Client
	t.Cleanup(func() { lifecycle.Client = old })
	lifecycle.Client = "1.1.0"
	h, err := Parse("svc", []byte("#!/bin/bash\n#MIN_VERSION: 1.2.0\n#DESC: a service\n#DEP: samtools\n"))
	if !errors.Is(err, notation.ErrNewer) || h.Desc != "a service" || h.MinVersion != "1.2.0" || len(h.Deps) != 0 {
		t.Errorf("header = %+v, err = %v", h, err)
	}
}

func TestURLModeHeader(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{"", ""},
		{"#URL_MODE: strip\n", "strip"},
		{"#URL_MODE: Base\n", "base"},
		{"#URL_MODE: subdomain\n", "subdomain"},
	} {
		h, err := Parse("h", []byte("#DESC: x\n"+tc.line))
		if err != nil || h.URLMode != tc.want {
			t.Errorf("%q: URLMode = %q, err = %v; want %q", tc.line, h.URLMode, err, tc.want)
		}
	}
}

func TestURLModeValueIsRefusedByLine(t *testing.T) {
	for _, line := range []string{"#URL_MODE: path\n", "#URL_MODE:\n"} {
		_, err := Parse("h", []byte("#DESC: x\n"+line))
		if err == nil || !strings.Contains(err.Error(), "h:2") || !strings.Contains(err.Error(), "subdomain, strip and base") {
			t.Errorf("%q: err = %v; want one naming line 2 and the valid modes", line, err)
		}
	}
}

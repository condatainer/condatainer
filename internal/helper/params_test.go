package helper

import (
	"errors"
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/helper/helperscript"
)

func TestParseParamValues(t *testing.T) {
	got, err := ParseParamValues([]string{"auth=github", "PASSWORD=", "url=a=b"})
	if err != nil || !maps.Equal(got, map[string]string{"auth": "github", "PASSWORD": "", "url": "a=b"}) {
		t.Errorf("values = %v, %v", got, err)
	}
	for _, bad := range [][]string{{"auth"}, {"=x"}, {"a=1", "a=2"}} {
		if _, err := ParseParamValues(bad); !errors.Is(err, ErrParam) {
			t.Errorf("%q: err = %v, want ErrParam", bad, err)
		}
	}
}

var declared = []helperscript.Param{
	{Name: "auth", Default: "github", Values: []string{"github", "microsoft"}},
	{Name: "PASSWORD", Optional: true},
	{Name: "TOKEN"},
}

// Each row of the parameter table: a value given, or not, against what is declared.
func TestResolveParams(t *testing.T) {
	got, err := ResolveParams(declared, map[string]string{"TOKEN": "t"})
	if want := map[string]string{"auth": "github", "PASSWORD": "", "TOKEN": "t"}; err != nil || !maps.Equal(got, want) {
		t.Errorf("defaults: %v, %v; want %v", got, err, want)
	}
	got, err = ResolveParams(declared, map[string]string{"auth": "microsoft", "PASSWORD": "", "TOKEN": "t"})
	if err != nil || got["auth"] != "microsoft" || got["PASSWORD"] != "" {
		t.Errorf("given: %v, %v", got, err)
	}

	var missing *ErrMissingParam
	if _, err := ResolveParams(declared, nil); !errors.As(err, &missing) || len(missing.Params) != 1 || missing.Params[0].Name != "TOKEN" {
		t.Errorf("not given: err = %v, want TOKEN missing", err)
	}
	for given, want := range map[string]map[string]string{
		"not one of":            {"auth": "gitlab", "TOKEN": "t"},
		"cannot be empty":       {"TOKEN": ""},
		"not a parameter":       {"TOKEN": "t", "token": "t"},
		"auth= cannot be empty": {"auth": "", "TOKEN": "t"},
	} {
		_, err := ResolveParams(declared, want)
		if !errors.Is(err, ErrParam) {
			t.Errorf("%s: err = %v, want ErrParam", given, err)
		}
	}
}

// History keeps what was given, and leaves out a value equal to its default so a new default reaches a rerun.
func TestGivenParams(t *testing.T) {
	got := givenParams(declared, map[string]string{"auth": "github", "PASSWORD": "", "TOKEN": "t", "other": "x"})
	if want := map[string]string{"PASSWORD": "", "TOKEN": "t"}; !maps.Equal(got, want) {
		t.Errorf("given = %v, want %v", got, want)
	}
}

// A list that fits is shown whole; a longer one is grouped by minor version, never cut.
func TestFormatChoices(t *testing.T) {
	choices := []string{"r/4.5.1", "r/4.5.0", "r/4.4.3", "r/4.4.2"}
	if got := FormatChoices(choices, 0, 4); got != "r/4.5.1, r/4.5.0, r/4.4.3, r/4.4.2" {
		t.Errorf("no width: %q", got)
	}
	if got := FormatChoices(choices, 40, 4); got != "r/4.5.1, r/4.5.0, r/4.4.3, r/4.4.2" {
		t.Errorf("fits: %q", got)
	}
	got := FormatChoices(choices, 20, 4)
	if !strings.Contains(got, "r/4.5") || !strings.Contains(got, "(.1)") || !strings.Contains(got, "r/4.4") || strings.Contains(got, ".0") || strings.Contains(got, "\n") {
		t.Errorf("grouped: %q", got)
	}
	if got := FormatChoices([]string{"github", "microsoft"}, 5, 4); got != "github,\n    microsoft" {
		t.Errorf("no versions: %q", got)
	}
}

// A grouped list that still does not fit wraps after a comma, each line within width and indented.
func TestFormatChoicesWraps(t *testing.T) {
	var choices []string
	for _, v := range []string{"4.6.2", "4.5.1", "4.4.3", "4.3.3", "4.2.3", "4.1.3", "4.0.5", "3.6.3"} {
		choices = append(choices, "r/"+v)
	}
	got := FormatChoices(choices, 40, 6)
	lines := strings.Split(got, "\n")
	if len(lines) < 2 {
		t.Fatalf("not wrapped: %q", got)
	}
	plain := regexp.MustCompile("\x1b\\[[0-9;]*m")
	for i, line := range lines {
		line = plain.ReplaceAllString(line, "")
		if i > 0 {
			if !strings.HasPrefix(line, "      ") {
				t.Errorf("line %d not indented: %q", i, line)
			}
			line = line[6:]
		}
		if len(line) > 40 {
			t.Errorf("line %d over 40 columns: %q", i, line)
		}
	}
	if !strings.HasSuffix(plain.ReplaceAllString(got, ""), "r/3.6(.3)") {
		t.Errorf("last group missing: %q", got)
	}
}

func TestPrintPackages(t *testing.T) {
	for _, tt := range []struct{ header, want string }{
		{"#ENV_PACKAGE: r-base min=4.4 max=4.5 pin=true\n#ENV_PACKAGE: conda-forge::jupyterlab min=4\n#ENV_PACKAGE: git\n",
			"\nEnvironment overlay packages (--env-overlay PATH):\n" +
				"  r-base       min=4.4 max=4.5  pin recommended\n" +
				"  conda-forge::jupyterlab min=4\n" +
				"  git\n"},
		{"#ENV_REQUIRED:\n", "\nNeeds a writable environment overlay (--env-overlay PATH).\n"},
		{"#DESC: none\n", ""},
	} {
		h, err := helperscript.Parse("h", []byte(tt.header))
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		printPackages(&out, h)
		if out.String() != tt.want {
			t.Errorf("%q printed\n%q, want\n%q", tt.header, out.String(), tt.want)
		}
	}
}

func TestPrintEnvVars(t *testing.T) {
	h, err := helperscript.Parse("h", []byte("#ENV_VAR: R_LIBS_USER value=/cnt_pkg/R/%v desc='R packages'\n#ENV_VAR: PYTHONNOUSERSITE value=1\n"))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	printEnvVars(&out, h)
	if want := "\nVariables for the environment overlay, in its .env file:\n  R_LIBS_USER=/cnt_pkg/R/%v  ## R packages\n  PYTHONNOUSERSITE=1\n"; out.String() != want {
		t.Errorf("printed %q, want %q", out.String(), want)
	}
}

// A job exports each value under the variable the parameter names.
func TestExportedParams(t *testing.T) {
	declared := []helperscript.Param{{Name: "password", Export: "PASSWORD"}, {Name: "auth"}, {Name: "unset"}}
	got := exportedParams(declared, map[string]string{"password": "pw", "auth": "github"})
	if !maps.Equal(got, map[string]string{"PASSWORD": "pw", "auth": "github"}) {
		t.Errorf("exportedParams = %v", got)
	}
}

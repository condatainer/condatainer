package recipe

import (
	"maps"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/module"
)

// varRecipe is a template of one version list, with the given lines between its #PH: and its body.
func varRecipe(lines string) string {
	return "#!/bin/bash\n#TARGET: tool/{{version}}\n#PH: version values=3.10.5,3.11.0\n" + lines + "echo {{java}} > $CNT_BUILD_PREFIX/java\n"
}

func TestExpandFillsAVarByItsCondition(t *testing.T) {
	rec, err := Parse("tool", strings.NewReader(varRecipe(
		"#VAR: java value=17 ph.version=..3.10\n"+
			"#VAR: java value=21 ph.version=3.11..\n"+
			"#INPUT: jdk arch=amd64 url=https://example.org/{{java}}/jdk.tar.gz\n"+
			"#ENV: TOOL_JAVA value={{java}}\n"+
			"#TEST: test {{java}}\n")))
	if err != nil {
		t.Fatal(err)
	}
	for version, java := range map[string]string{"3.10.5": "17", "3.11.0": "21"} {
		out, err := Expand(rec, map[string]string{"version": version})
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(out.Vars, map[string]string{"java": java}) {
			t.Errorf("%s: Vars = %v", version, out.Vars)
		}
		if !strings.Contains(string(out.Script()), "echo "+java+" >") {
			t.Errorf("%s: script keeps %s", version, out.Script())
		}
		got := []string{out.Inputs[0].URL, out.Env[0].Value(nil), out.Tests[0]}
		want := []string{"https://example.org/" + java + "/jdk.tar.gz", java, "test " + java}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s: filled %v, want %v", version, got, want)
		}
		if string(out.Text) != string(rec.Text) {
			t.Errorf("%s: Text changed", version)
		}
	}
}

func TestVarConditions(t *testing.T) {
	for condition, want := range map[string]string{
		"3.10":             "3.10 3.10.5",
		"3.11..":           "3.11 3.12.1",
		"..3.10":           "3.9 3.10 3.10.5",
		"3.10..3.11":       "3.10 3.10.5 3.11",
		"..3.9,3.12..":     "3.9 3.12.1",
		"3.9,3.11":         "3.9 3.11",
		"3.10.5..3.10":     "3.10.5",
		"2026.11.1-204":    "2026.11.1-204",
		"..2026.11.1-204,": "",
	} {
		ranges, err := parseRanges(condition)
		if want == "" {
			if err == nil {
				t.Errorf("parseRanges(%q) was accepted", condition)
			}
			continue
		}
		if err != nil {
			t.Fatalf("parseRanges(%q): %v", condition, err)
		}
		line := VarLine{When: map[string][]module.Dep{"v": ranges}}
		versions := []string{"3.9", "3.10", "3.10.5", "3.11", "3.12.1"}
		if strings.Contains(condition, "-") {
			versions = []string{"2026.11.1-204", "2026.12.0-1"}
		}
		var got []string
		for _, v := range versions {
			if line.matches(map[string]string{"v": v}) {
				got = append(got, v)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q matches %v, want %s", condition, got, want)
		}
	}
}

func TestVarRefusals(t *testing.T) {
	both := "#VAR: java value=17\n"
	for name, c := range map[string]struct{ lines, want string }{
		"no line for a value": {"#VAR: java value=17 ph.version=..3.10\n", "java has no line for version=3.11.0"},
		"two lines for one":   {"#VAR: java value=17 ph.version=..3.11\n#VAR: java value=21 ph.version=3.11..\n", "two lines for version=3.11.0"},
		"set twice":           {both + both, "java is set on line"},
		"a fallback":          {both + "#VAR: java value=21 ph.version=3.11\n", "two lines for version=3.11.0"},
		"unknown axis":        {"#VAR: java value=17 ph.release=1\n", "no #PH: declares release"},
		"named as an axis":    {both + "#VAR: version value=1\n", "version is a #PH: axis too"},
		"no value":            {"#VAR: java\n", "value= is required"},
		"a path as value":     {"#VAR: java value=a/b\n", "value="},
		"a strict bound":      {"#VAR: java value=17 ph.version=<3.11\n", "ph.version="},
		"an empty range":      {"#VAR: java value=17 ph.version=3.12..3.11\n", "admits no version"},
		"no end":              {"#VAR: java value=17 ph.version=..\n", "one side at least"},
		"in #DESC:":           {both + "#DESC: with Java {{java}}\n", "only #INPUT:, #ENV: and #TEST:"},
		"in #DEP:":            {both + "#DEP: openjdk/{{java}}\n", "only #INPUT:, #ENV: and #TEST:"},
		"in #LICENSE:":        {both + "#LICENSE: {{java}}\n", "only #INPUT:, #ENV: and #TEST:"},
	} {
		_, err := Parse("tool", strings.NewReader(varRecipe(c.lines)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}

	_, err := Parse("tool", strings.NewReader("#!/bin/bash\n#VAR: java value=17\necho {{java}} $CNT_BUILD_PREFIX\n"))
	if err == nil || !strings.Contains(err.Error(), "no #PH:") {
		t.Errorf("a #VAR: without #PH: gave %v", err)
	}
}

// A listed value is checked when the recipe is read, and one a * accepts when it is expanded.
func TestVarOfAnOpenList(t *testing.T) {
	rec, err := Parse("tool", strings.NewReader("#!/bin/bash\n#TARGET: tool/{{version}}\n#PH: version values=3.10.5,*\n"+
		"#VAR: java value=17 ph.version=..3.10\necho {{java}} $CNT_BUILD_PREFIX\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Expand(rec, map[string]string{"version": "3.10.1"}); err != nil {
		t.Errorf("a value in the range: %v", err)
	}
	if _, err := Expand(rec, map[string]string{"version": "3.11.0"}); err == nil || !strings.Contains(err.Error(), "java has no line for version=3.11.0") {
		t.Errorf("a value outside it: %v", err)
	}
}

// Each architecture is checked against its own lists, and a var may take two axes.
func TestVarCoverageByArchitectureAndAxes(t *testing.T) {
	head := "#!/bin/bash\n#TARGET: tool/{{variant}}/{{version}}\n#PH: variant values=full,slim\n" +
		"#PH: version values=3.10,3.11 arch=amd64\n#PH: version values=3.10 arch=arm64\n"
	body := "echo {{java}} $CNT_BUILD_PREFIX\n"
	ok := "#VAR: java value=17 ph.version=3.10\n#VAR: java value=21 ph.version=3.11 ph.variant=full\n#VAR: java value=22 ph.version=3.11 ph.variant=slim\n"
	if _, err := Parse("tool", strings.NewReader(head+ok+body)); err != nil {
		t.Fatal(err)
	}
	missing := "#VAR: java value=17 ph.version=3.10\n#VAR: java value=21 ph.version=3.11 ph.variant=full\n"
	_, err := Parse("tool", strings.NewReader(head+missing+body))
	if err == nil || !strings.Contains(err.Error(), "java has no line for variant=slim version=3.11") {
		t.Errorf("err = %v", err)
	}
}

func TestUnusedVarIsWarnedOf(t *testing.T) {
	for body, warns := range map[string]bool{
		"echo {{jvaa}} $CNT_BUILD_PREFIX\n":              true,
		"# {{java}}\necho $CNT_BUILD_PREFIX\n":           true,
		"echo {{java}} $CNT_BUILD_PREFIX\n":              false,
		"#TEST: test {{java}}\necho $CNT_BUILD_PREFIX\n": false,
	} {
		_, notes, err := Check("tool", []byte("#!/bin/bash\n#TARGET: tool/{{version}}\n#PH: version values=1\n#VAR: java value=17\n"+body))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(notes.Warnings) > 0; got != warns {
			t.Errorf("%q: warnings = %v", body, notes.Warnings)
		}
	}
}

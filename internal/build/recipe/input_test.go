package recipe

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/utils"
)

func TestReadSource(t *testing.T) {
	rec := parse(t, "recipes/cellranger/9.0.1", strings.Join([]string{
		"#INPUT: gtf arch=noarch url=https://example.invalid/a.gtf.gz?x=1",
		"#INPUT: crx arch=amd64,arm64 prompt='10x links expire after one day. Paste the link'",
		"echo build",
	}, "\n"))

	want := []Input{
		{Name: "gtf", Arch: Arches{ArchNoarch}, URL: "https://example.invalid/a.gtf.gz?x=1", Line: 1},
		{Name: "crx", Arch: Arches{ArchAMD64, ArchARM64}, Prompt: "10x links expire after one day. Paste the link", Line: 2},
	}
	if !slices.EqualFunc(rec.Inputs, want, func(a, b Input) bool {
		return a.Name == b.Name && slices.Equal(a.Arch, b.Arch) && a.URL == b.URL && a.Prompt == b.Prompt && a.Line == b.Line
	}) {
		t.Errorf("Inputs = %+v, want %+v", rec.Inputs, want)
	}
}

// A #INPUT: line that breaks a rule of its own is refused on its line.
func TestReadInputRefuses(t *testing.T) {
	for line, want := range map[string]string{
		"#INPUT: gtf url=https://a":                                                   "arch= is required",
		"#INPUT: gtf arch=x86_64 url=https://a":                                       "not an architecture",
		"#INPUT: gtf arch=amd64,amd64 url=https://a":                                  "listed twice",
		"#INPUT: gtf arch=noarch,amd64 url=https://a":                                 "listed alone",
		"#INPUT: gtf arch=noarch":                                                     "url= or prompt= is required",
		"#INPUT: gtf arch=noarch url=https://a prompt=p":                              "write one",
		"#INPUT: crx arch=amd64 ask=true prompt=p":                                    "ask",
		"#INPUT: my-gtf arch=noarch url=https://a":                                    "not an input name",
		"#INPUT: 1gtf arch=noarch url=https://a":                                      "not an input name",
		"#INPUT: gtf arch=noarch url=https://a url=https://b":                         "url",
		"#INPUT: gtf arch=noarch url=https://a mirror=https://b":                      "mirror",
		"#INPUT: bin arch=amd64 url=https://a\n#INPUT: bin arch=amd64 url=https://b":  "2: #INPUT: bin is for one architecture twice, here and on line 1",
		"#INPUT: bin arch=noarch url=https://a\n#INPUT: bin arch=arm64 url=https://b": "2: #INPUT: bin is for one architecture twice, here and on line 1",
		"#INPUT: a arch=amd64 url=https://a\n#INPUT: b arch=arm64 url=https://b":      "no architecture",
		"#INPUT: gtf arch=noarch url=ftp://example.org/a.gtf":                         "not an http or https link",
		"#INPUT: gtf arch=noarch url=example.org/a.gtf":                               "not an http or https link",
		"#INPUT: gtf arch=noarch url=https:///a.gtf":                                  "not an http or https link",
	} {
		_, err := Parse("recipes/tool/1", strings.NewReader(line+"\necho build\n"))
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want ErrInvalid containing %q", line, err, want)
		}
	}
}

// A recipe builds where every input name has a line, with noarch covering all.
func TestRecipeArchIsDerivedFromItsSources(t *testing.T) {
	for text, want := range map[string][]Arch{
		"echo build\n": nil,
		"#INPUT: jar arch=noarch url=https://a\n":                                        {ArchNoarch},
		"#INPUT: bin arch=amd64 url=https://a\n":                                         {ArchAMD64},
		"#INPUT: bin arch=amd64 url=https://a\n#INPUT: bin arch=arm64 url=https://b\n":   {ArchAMD64, ArchARM64},
		"#INPUT: bin arch=amd64,arm64 prompt=p\n#INPUT: gtf arch=noarch url=https://g\n": {ArchAMD64, ArchARM64},
		"#INPUT: bin arch=amd64 url=https://a\n#INPUT: gtf arch=noarch url=https://g\n":  {ArchAMD64},
		// A script that runs micromamba is never noarch.
		"#INPUT: jar arch=noarch url=https://a\nmicromamba install -p \"$CNT_BUILD_PREFIX/jdk\" openjdk\n": nil,
		"#INPUT: jar arch=noarch url=https://a\n# micromamba is not run\n":                                 {ArchNoarch},
		"#INPUT: bin arch=amd64 url=https://a\nmicromamba install openjdk\n":                               {ArchAMD64},
	} {
		if got := parse(t, "recipes/tool/1", text).Arch; !slices.Equal(got, want) {
			t.Errorf("%q: Arch = %v, want %v", text, got, want)
		}
	}
}

func TestExpandSubstitutesInputURLs(t *testing.T) {
	rec := parse(t, "recipes/grch38/gtf-gencode", strings.Join([]string{
		"#TARGET:grch38/gtf-gencode/{{gencode_version}}",
		"#PH: gencode_version values=49,48",
		"#INPUT: gtf arch=noarch url=https://example.invalid/release_{{gencode_version}}/v{{gencode_version}}.gtf.gz",
		"echo build",
	}, "\n"))

	out, err := Expand(rec, map[string]string{"gencode_version": "49"})
	if err != nil {
		t.Fatal(err)
	}
	want := "https://example.invalid/release_49/v49.gtf.gz"
	if got := out.Inputs[0].URL; got != want {
		t.Errorf("expanded URL = %q, want %q", got, want)
	}
	if out.Inputs[0].Name != "gtf" {
		t.Errorf("name = %q, want it unchanged by expansion", out.Inputs[0].Name)
	}
	// The template itself must keep its tokens: it is what the artifact embeds.
	if got := rec.Inputs[0].URL; !strings.Contains(got, "{{gencode_version}}") {
		t.Errorf("template URL = %q, want its tokens intact", got)
	}
}

// #INPUT: is a comment, so it is stripped from the recipe preimage like every
// other annotation. Changing a URL must not move a key by itself — only the
// bytes it served can, through the src= lines.
func TestInputLineLeavesTheRecipePreimage(t *testing.T) {
	const body = "#TYPE:data\n#INPUT: gtf arch=noarch url=%s\necho build\n"
	a := utils.StripComments([]byte(strings.ReplaceAll(body, "%s", "https://example.invalid/a")))
	b := utils.StripComments([]byte(strings.ReplaceAll(body, "%s", "https://mirror.invalid/a")))
	if string(a) != string(b) {
		t.Errorf("a changed #INPUT: URL moved the recipe preimage:\n%s\n%s", a, b)
	}
}

// The prompts are the asked inputs in declaration order, so answers split by count alone.
func TestPromptsListTheAsksInOrder(t *testing.T) {
	rec := parse(t, "recipes/cellranger/9.0.1", strings.Join([]string{
		"#TYPE:app",
		"#INPUT: crx arch=amd64,arm64 prompt='first ask'",
		"#INPUT: gtf arch=noarch url=https://example.invalid/a.gtf",
		"#INPUT: idx arch=amd64,arm64 prompt='second ask'",
		"echo build",
	}, "\n"))

	want := []string{"first ask", "second ask"}
	if got := rec.Prompts(runtime.GOARCH); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("Prompts() = %v, want %v", got, want)
	}
}

func TestExpandSubstitutesTheAskPrompt(t *testing.T) {
	rec := parse(t, "recipes/grch38/x", strings.Join([]string{
		"#TARGET:grch38/x/{{v}}",
		"#PH: v values=1,2",
		"#INPUT: crx arch=noarch prompt='paste the link for release {{v}}'",
		"echo build",
	}, "\n"))
	out, err := Expand(rec, map[string]string{"v": "2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := out.Inputs[0].Prompt; got != "paste the link for release 2" {
		t.Errorf("prompt = %q, want the placeholder substituted", got)
	}
}

// A definition is built by apptainer, not run as a script, so nothing would
// fetch a #INPUT: or run a #TEST:. Declaring one is refused rather than silently ignored.
func TestDefinitionRefusesInputAndTest(t *testing.T) {
	for _, tc := range []struct{ name, header, key string }{
		{"input", "#INPUT: gtf arch=noarch url=https://example.invalid/a", "#INPUT"},
		{"ask input", "#INPUT: crx arch=amd64 prompt='paste the link'", "#INPUT"},
		{"test", "#TEST: true", "#TEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("recipes/ubuntu24/thing.def",
				strings.NewReader(tc.header+"\nBootstrap: docker\nFrom: ubuntu:24.04\n"))
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.key+":") ||
				!strings.Contains(err.Error(), "definition") {
				t.Errorf("err = %v, want a refusal naming %s on a definition", err, tc.key)
			}
		})
	}

	// The same header stays legal in a script recipe.
	parse(t, "recipes/grch38/idx",
		"#TYPE:data\n#INPUT: gtf arch=noarch url=https://example.invalid/a\necho build\n")
}

func TestSourcesFor(t *testing.T) {
	rec := parse(t, "recipes/tool/1", strings.Join([]string{
		"#INPUT: bin arch=amd64 url=https://example.invalid/tool-x64",
		"#INPUT: bin arch=arm64 url=https://example.invalid/tool-a64",
		"#INPUT: pkg arch=arm64 prompt='paste the arm64 link'",
		"#INPUT: gtf arch=noarch url=https://example.invalid/a.gtf",
	}, "\n")+"\n")
	got, err := rec.InputsFor("arm64")
	if err != nil || len(got) != 3 || got[0].URL != "https://example.invalid/tool-a64" || got[1].Prompt != "paste the arm64 link" || got[2].Name != "gtf" {
		t.Fatalf("InputsFor(arm64) = %+v, %v", got, err)
	}
}

// An asked input for one architecture is a question only on that architecture.
func TestPromptsCountOnlyTheAsksOfTheArchitecture(t *testing.T) {
	rec := parse(t, "recipes/tool/1.0", strings.Join([]string{
		"#TYPE:app",
		"#INPUT: pkg arch=arm64 prompt='arm64 link'",
		"#INPUT: pkg arch=amd64 url=https://example.invalid/tool-amd64.tar.gz",
		"echo build",
	}, "\n"))

	if got := rec.Prompts("arm64"); len(got) != 1 || got[0] != "arm64 link" {
		t.Errorf("Prompts(arm64) = %q, want the arm64 ask", got)
	}
	if got := rec.Prompts("amd64"); len(got) != 0 {
		t.Errorf("Prompts(amd64) = %q, want none", got)
	}
}

// A definition takes #INPUT: only with a %post, and its noarch lines restrict nothing.
func TestDefinitionInputs(t *testing.T) {
	const header = "Bootstrap: docker\nFrom: ubuntu:24.04\n"
	const post = "%post -c /bin/bash\n  true\n"
	noarch := "#INPUT: deb arch=noarch url=https://example.org/a.deb\n"

	if _, _, err := Check("os.def", []byte(noarch+header+"%files\n  a /a\n")); err == nil || !strings.Contains(err.Error(), "%post") {
		t.Errorf("a definition with no %%post: error = %v", err)
	}
	for _, tc := range []struct {
		name, headers string
		want          []Arch
	}{
		{"noarch", noarch, nil},
		{"noarch with a list for one machine", "#TARGET: u/a/{{v}}\n#PH: v arch=amd64 values=1\n" + noarch, []Arch{ArchAMD64}},
		{"one machine's file", "#INPUT: deb arch=amd64 url=https://example.org/a.deb\n", []Arch{ArchAMD64}},
	} {
		rec, _, err := Check("os.def", []byte(tc.headers+header+post))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
		} else if !slices.Equal(rec.Arch, tc.want) || len(rec.Inputs) != 1 {
			t.Errorf("%s: Arch = %v with %d inputs, want %v", tc.name, rec.Arch, len(rec.Inputs), tc.want)
		}
	}
}

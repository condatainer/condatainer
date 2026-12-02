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
		"#SOURCE: gtf arch=noarch url=https://example.invalid/a.gtf.gz?x=1",
		"#SOURCE: crx arch=amd64,arm64 prompt='10x links expire after one day. Paste the link'",
		"echo build",
	}, "\n"))

	want := []Source{
		{Name: "gtf", Arch: Arches{ArchNoarch}, URL: "https://example.invalid/a.gtf.gz?x=1", Line: 1},
		{Name: "crx", Arch: Arches{ArchAMD64, ArchARM64}, Prompt: "10x links expire after one day. Paste the link", Line: 2},
	}
	if !slices.EqualFunc(rec.Sources, want, func(a, b Source) bool {
		return a.Name == b.Name && slices.Equal(a.Arch, b.Arch) && a.URL == b.URL && a.Prompt == b.Prompt && a.Line == b.Line
	}) {
		t.Errorf("Sources = %+v, want %+v", rec.Sources, want)
	}
}

// A #SOURCE: line that breaks a rule of its own is refused on its line.
func TestReadSourceRefuses(t *testing.T) {
	for line, want := range map[string]string{
		"#SOURCE: gtf url=https://a":                                                    "arch= is required",
		"#SOURCE: gtf arch=x86_64 url=https://a":                                        "not an architecture",
		"#SOURCE: gtf arch=amd64,amd64 url=https://a":                                   "listed twice",
		"#SOURCE: gtf arch=noarch,amd64 url=https://a":                                  "listed alone",
		"#SOURCE: gtf arch=noarch":                                                      "url= or prompt= is required",
		"#SOURCE: gtf arch=noarch url=https://a prompt=p":                               "write one",
		"#SOURCE: crx arch=amd64 ask=true prompt=p":                                     "ask",
		"#SOURCE: my-gtf arch=noarch url=https://a":                                     "not a source name",
		"#SOURCE: 1gtf arch=noarch url=https://a":                                       "not a source name",
		"#SOURCE: gtf arch=noarch url=https://a url=https://b":                          "url",
		"#SOURCE: gtf arch=noarch url=https://a mirror=https://b":                       "mirror",
		"#SOURCE: bin arch=amd64 url=https://a\n#SOURCE: bin arch=amd64 url=https://b":  "2: #SOURCE: bin is for one architecture twice, here and on line 1",
		"#SOURCE: bin arch=noarch url=https://a\n#SOURCE: bin arch=arm64 url=https://b": "2: #SOURCE: bin is for one architecture twice, here and on line 1",
		"#SOURCE: a arch=amd64 url=https://a\n#SOURCE: b arch=arm64 url=https://b":      "no architecture",
		"#SOURCE: gtf arch=noarch url=ftp://example.org/a.gtf":                          "not an http or https link",
		"#SOURCE: gtf arch=noarch url=example.org/a.gtf":                                "not an http or https link",
		"#SOURCE: gtf arch=noarch url=https:///a.gtf":                                   "not an http or https link",
	} {
		_, err := Parse("recipes/tool/1", strings.NewReader(line+"\necho build\n"))
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want ErrInvalid containing %q", line, err, want)
		}
	}
}

// A recipe builds where every source name has a line, with noarch covering all.
func TestRecipeArchIsDerivedFromItsSources(t *testing.T) {
	for text, want := range map[string][]Arch{
		"echo build\n": nil,
		"#SOURCE: jar arch=noarch url=https://a\n":                                         {ArchNoarch},
		"#SOURCE: bin arch=amd64 url=https://a\n":                                          {ArchAMD64},
		"#SOURCE: bin arch=amd64 url=https://a\n#SOURCE: bin arch=arm64 url=https://b\n":   {ArchAMD64, ArchARM64},
		"#SOURCE: bin arch=amd64,arm64 prompt=p\n#SOURCE: gtf arch=noarch url=https://g\n": {ArchAMD64, ArchARM64},
		"#SOURCE: bin arch=amd64 url=https://a\n#SOURCE: gtf arch=noarch url=https://g\n":  {ArchAMD64},
	} {
		if got := parse(t, "recipes/tool/1", text).Arch; !slices.Equal(got, want) {
			t.Errorf("%q: Arch = %v, want %v", text, got, want)
		}
	}
}

func TestExpandSubstitutesSourceURLs(t *testing.T) {
	rec := parse(t, "recipes/grch38/gtf-gencode", strings.Join([]string{
		"#TARGET:grch38/gtf-gencode/{gencode_version}",
		"#PH: gencode_version values=49,48",
		"#SOURCE: gtf arch=noarch url=https://example.invalid/release_{gencode_version}/v{gencode_version}.gtf.gz",
		"echo build",
	}, "\n"))

	out, err := Expand(rec, map[string]string{"gencode_version": "49"})
	if err != nil {
		t.Fatal(err)
	}
	want := "https://example.invalid/release_49/v49.gtf.gz"
	if got := out.Sources[0].URL; got != want {
		t.Errorf("expanded URL = %q, want %q", got, want)
	}
	if out.Sources[0].Name != "gtf" {
		t.Errorf("name = %q, want it unchanged by expansion", out.Sources[0].Name)
	}
	// The template itself must keep its tokens: it is what the artifact embeds.
	if got := rec.Sources[0].URL; !strings.Contains(got, "{gencode_version}") {
		t.Errorf("template URL = %q, want its tokens intact", got)
	}
}

// #SOURCE: is a comment, so it is stripped from the recipe preimage like every
// other annotation. Changing a URL must not move a key by itself — only the
// bytes it served can, through the src= lines.
func TestSourceLineLeavesTheRecipePreimage(t *testing.T) {
	const body = "#TYPE:data\n#SOURCE: gtf arch=noarch url=%s\necho build\n"
	a := utils.StripComments([]byte(strings.ReplaceAll(body, "%s", "https://example.invalid/a")))
	b := utils.StripComments([]byte(strings.ReplaceAll(body, "%s", "https://mirror.invalid/a")))
	if string(a) != string(b) {
		t.Errorf("a changed #SOURCE: URL moved the recipe preimage:\n%s\n%s", a, b)
	}
}

// The prompts are the asked sources in declaration order, so answers split by count alone.
func TestPromptsListTheAsksInOrder(t *testing.T) {
	rec := parse(t, "recipes/cellranger/9.0.1", strings.Join([]string{
		"#TYPE:app",
		"#SOURCE: crx arch=amd64,arm64 prompt='first ask'",
		"#SOURCE: gtf arch=noarch url=https://example.invalid/a.gtf",
		"#SOURCE: idx arch=amd64,arm64 prompt='second ask'",
		"echo build",
	}, "\n"))

	want := []string{"first ask", "second ask"}
	if got := rec.Prompts(runtime.GOARCH); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("Prompts() = %v, want %v", got, want)
	}
}

func TestExpandSubstitutesTheAskPrompt(t *testing.T) {
	rec := parse(t, "recipes/grch38/x", strings.Join([]string{
		"#TARGET:grch38/x/{v}",
		"#PH: v values=1,2",
		"#SOURCE: crx arch=noarch prompt='paste the link for release {v}'",
		"echo build",
	}, "\n"))
	out, err := Expand(rec, map[string]string{"v": "2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := out.Sources[0].Prompt; got != "paste the link for release 2" {
		t.Errorf("prompt = %q, want the placeholder substituted", got)
	}
}

// A definition is built by apptainer, not run as a script, so nothing would
// fetch a #SOURCE: or run a #TEST:. Declaring one is refused rather than silently ignored.
func TestDefinitionRefusesSourceAndTest(t *testing.T) {
	for _, tc := range []struct{ name, header, key string }{
		{"source", "#SOURCE: gtf arch=noarch url=https://example.invalid/a", "#SOURCE"},
		{"ask source", "#SOURCE: crx arch=amd64 prompt='paste the link'", "#SOURCE"},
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
		"#TYPE:data\n#SOURCE: gtf arch=noarch url=https://example.invalid/a\necho build\n")
}

func TestSourcesFor(t *testing.T) {
	rec := parse(t, "recipes/tool/1", strings.Join([]string{
		"#SOURCE: bin arch=amd64 url=https://example.invalid/tool-x64",
		"#SOURCE: bin arch=arm64 url=https://example.invalid/tool-a64",
		"#SOURCE: pkg arch=arm64 prompt='paste the arm64 link'",
		"#SOURCE: gtf arch=noarch url=https://example.invalid/a.gtf",
	}, "\n")+"\n")
	got, err := rec.SourcesFor("arm64")
	if err != nil || len(got) != 3 || got[0].URL != "https://example.invalid/tool-a64" || got[1].Prompt != "paste the arm64 link" || got[2].Name != "gtf" {
		t.Fatalf("SourcesFor(arm64) = %+v, %v", got, err)
	}
}

// An asked source for one architecture is a question only on that architecture.
func TestPromptsCountOnlyTheAsksOfTheArchitecture(t *testing.T) {
	rec := parse(t, "recipes/tool/1.0", strings.Join([]string{
		"#TYPE:app",
		"#SOURCE: pkg arch=arm64 prompt='arm64 link'",
		"#SOURCE: pkg arch=amd64 url=https://example.invalid/tool-amd64.tar.gz",
		"echo build",
	}, "\n"))

	if got := rec.Prompts("arm64"); len(got) != 1 || got[0] != "arm64 link" {
		t.Errorf("Prompts(arm64) = %q, want the arm64 ask", got)
	}
	if got := rec.Prompts("amd64"); len(got) != 0 {
		t.Errorf("Prompts(amd64) = %q, want none", got)
	}
}

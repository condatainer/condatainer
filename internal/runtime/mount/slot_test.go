package mount

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
)

// parse reads slots as a run script does: each #SLOT: line decoded, then checked by Run.
func parse(t *testing.T, text string) ([]Decl, error) {
	t.Helper()
	var lines []RunLine
	var problems []error
	for _, a := range notation.Scan([]byte(text)) {
		if a.Key != "#SLOT" {
			continue
		}
		var l RunLine
		if _, err := notation.Decode(a, &l); err != nil {
			problems = append(problems, fmt.Errorf("%w: %w", ErrInvalidSlot, err))
			continue
		}
		lines = append(lines, l)
	}
	decls, err := Run(lines)
	return decls, errors.Join(append(problems, err)...)
}

// parseHelper reads slots as a helper does, where optional= is an option.
func parseHelper(t *testing.T, text string) ([]Decl, error) {
	t.Helper()
	return ParseHelper([]byte(text))
}

func TestParseReadsEveryOption(t *testing.T) {
	decls, err := parseHelper(t, "#!/bin/bash\n"+
		"#SLOT: genome default=grch38/genome/gencode choices=grch38/genome/gencode,grcm39/genome/gencode env=GENOME_FASTA,GENOME_FAI desc='reference genome' sort=up ## note\n"+
		"#SLOT: trimmer bin=trim_galore optional=true desc=trimmer\n"+
		"#SLOT: annotation default=grch38/gtf/gencode/47 choices=grch38/gtf/gencode/47,* desc=annotation\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(decls) != 3 {
		t.Fatalf("decls = %+v", decls)
	}
	g := decls[0]
	if g.Name != "genome" || g.Default != "grch38/genome/gencode" || g.Open || g.Desc != "reference genome" || g.Line != 2 ||
		!slices.Equal(g.Choices, []string{"grch38/genome/gencode", "grcm39/genome/gencode"}) ||
		!slices.Equal(g.Env, []string{"GENOME_FASTA", "GENOME_FAI"}) {
		t.Errorf("genome = %+v", g)
	}
	if tr := decls[1]; !tr.Optional || !slices.Equal(tr.Bin, []string{"trim_galore"}) || tr.Default != "" {
		t.Errorf("trimmer = %+v", tr)
	}
	if !decls[2].Open || !slices.Equal(decls[2].Choices, []string{"grch38/gtf/gencode/47"}) {
		t.Errorf("annotation = %+v, want the list open after its trailing *", decls[2])
	}
}

func TestParseRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"bad name":             {"#SLOT: 2genome\n", "not a slot name"},
		"duplicate":            {"#SLOT: g\n#SLOT: g\n", "already declared on line 2"},
		"strict=":              {"#SLOT: g choices=a/b strict=false\n", "unknown option strict="},
		"default not a choice": {"#SLOT: g default=a/b choices=c/d\n", "is not one of choices="},
		"bare name":            {"#SLOT: g default=samtools\n", `"samtools" is a bare name`},
		"bare choice":          {"#SLOT: g choices=samtools,samtools/1.22\n", `"samtools" is a bare name`},
		"invalid character":    {"#SLOT: g default=a/b>1\n", "'>' is not allowed"},
		"token":                {"#SLOT: g default=a/{X}\n", "{KEY} token"},
		"empty entry":          {"#SLOT: g env=A,,B\n", "empty entry"},
		"star alone":           {"#SLOT: g choices=*\n", "no entry besides *"},
		"bad sort":             {"#SLOT: g choices=a/1,a/2 sort=asc\n", "sort="},
		"bad variable":         {"#SLOT: g env=1BAD\n", "not a variable name"},
		"bad command":          {"#SLOT: g bin=bin/tool\n", "not a command name or an absolute path"},
		"untidy path":          {"#SLOT: g bin=/usr//bin/R\n", "not a command name or an absolute path"},
		"unknown option":       {"#SLOT: g colour=red\n", "unknown option colour="},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parse(t, "#!/bin/bash\n"+tc.text)
			if err == nil || !errors.Is(err, ErrInvalidSlot) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want ErrInvalidSlot containing %q", err, tc.want)
			}
		})
	}
}

// A helper slot may leave out desc=, as a run slot does.
func TestHelperSlotDescIsOptional(t *testing.T) {
	decls, err := parseHelper(t, "#!/bin/bash\n#SLOT: r choices=r/4.5.1,r/4.4.3\n")
	if err != nil || len(decls) != 1 || decls[0].Desc != "" {
		t.Errorf("decls = %+v, err = %v", decls, err)
	}
}

// A helper slot's optional=true takes no default.
func TestParseHelperRefuses(t *testing.T) {
	for text, want := range map[string]string{
		"#SLOT: g optional=true default=a/b desc=x\n": "cannot have a default",
	} {
		if _, err := parseHelper(t, "#!/bin/bash\n"+text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want it to contain %q", text, err, want)
		}
	}
}

func TestCoversMatchesWholeParts(t *testing.T) {
	choices := []string{"grch38/genome/gencode", "grcm39/genome/gencode"}
	for name, want := range map[string]bool{
		"grch38/genome/gencode":        true,
		"grch38/genome/gencode/49":     true,
		"grcm39/genome/gencode":        true,
		"grch38/genome/gencode2":       false,
		"grch38/genome":                false,
		"grch38_grcm39/genome/gencode": false,
	} {
		if got := Covers(choices, name); got != want {
			t.Errorf("Covers(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestBind(t *testing.T) {
	decls, err := parseHelper(t, "#SLOT: genome default=grch38/genome/gencode choices=grch38/genome/gencode,grcm39/genome/gencode desc=g\n"+
		"#SLOT: index desc=i\n#SLOT: extra optional=true desc=e\n")
	if err != nil {
		t.Fatal(err)
	}

	bound, err := Bind(decls, []string{"genome=grcm39/genome/gencode", "index=star/2.7"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(bound) != 3 || bound[0].Requested != "grcm39/genome/gencode" || bound[0].Source != FromFlag ||
		bound[1].Requested != "star/2.7" || bound[2].Bound() {
		t.Errorf("bound = %+v, want the two flags and the optional slot left unbound", bound)
	}

	bound, err = Bind(decls, []string{"index=star/2.7"}, "", nil)
	if err != nil || bound[0].Requested != "grch38/genome/gencode" || bound[0].Source != FromDefault {
		t.Errorf("bound = %+v, err = %v, want the default", bound, err)
	}
}

// A choice written under the distro keeps its whole name, so no other overlay of the short name answers.
func TestBindKeepsAChoiceWrittenUnderTheDistro(t *testing.T) {
	decls := []Decl{{Name: "r", Choices: []string{"r/4.5.3"}}}
	bound, err := Bind(decls, []string{"r=ubuntu24/r/4.5.3"}, "ubuntu24", nil)
	if err != nil || bound[0].Requested != "ubuntu24/r/4.5.3" {
		t.Errorf("on its own distro: %+v, %v", bound, err)
	}
	if _, err := Bind(decls, []string{"r=ubuntu24/r/4.5.3"}, "ubuntu22", nil); err == nil {
		t.Error("another distro's overlay was taken")
	}
}

func TestBindReportsUnboundSlots(t *testing.T) {
	decls, _ := parse(t, "#SLOT: genome\n#SLOT: index\n")
	bound, err := Bind(decls, []string{"genome=a/b"}, "", nil)
	var unbound *UnboundError
	if !errors.As(err, &unbound) || !errors.Is(err, ErrUnbound) || len(unbound.Slots) != 1 || unbound.Slots[0].Name != "index" {
		t.Fatalf("err = %v, want index reported unbound", err)
	}
	if len(bound) != 1 || bound[0].Name != "genome" {
		t.Errorf("bound = %+v, want the slot that did bind", bound)
	}
}

func TestUnboundErrorSaysWhatToType(t *testing.T) {
	r, index := Decl{Name: "r"}, Decl{Name: "index"}
	for want, slots := range map[string][]Decl{
		"slot r has no overlay: give --slot r=OVERLAY":                               {r},
		"slots r, index have no overlay: give --slot r=OVERLAY --slot index=OVERLAY": {r, index},
	} {
		if got := (&UnboundError{Slots: slots}).Error(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestBindRefuses(t *testing.T) {
	decls, _ := parse(t, "#SLOT: genome default=a/g choices=a/g,b/g\n#SLOT: open choices=a/x,* default=a/x\n")
	for name, tc := range map[string]struct {
		values []string
		want   string
	}{
		"not NAME=OVERLAY": {[]string{"genome"}, "is not NAME=OVERLAY"},
		"unknown slot":     {[]string{"index=a/b"}, `no slot "index" is declared; the script declares genome, open`},
		"twice":            {[]string{"genome=a/g", "genome=b/g"}, "bound twice"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Bind(decls, tc.values, "", nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	// A list that ends in * lets any overlay in.
	if bound, err := Bind(decls, []string{"open=zzz/anything"}, "", nil); err != nil || bound[1].Requested != "zzz/anything" {
		t.Errorf("an open list refused an unlisted overlay: %v", err)
	}
	if _, err := Bind(nil, []string{"x=y"}, "", nil); err == nil || !strings.Contains(err.Error(), "declares no slots") {
		t.Errorf("a flag with no slots declared: %v", err)
	}
}

func TestShortNamesStandForTheirOverlay(t *testing.T) {
	decls, err := parse(t, "#!/bin/bash\n#SLOT: genome default=human choices=human=grch38/genome/gencode,mouse=grcm39/genome/gencode,grch38_grcm39/genome/gencode\n")
	if err != nil {
		t.Fatal(err)
	}
	d := decls[0]
	if d.Default != "grch38/genome/gencode" || d.Aliases["mouse"] != "grcm39/genome/gencode" ||
		!slices.Equal(d.Choices, []string{"grch38/genome/gencode", "grcm39/genome/gencode", "grch38_grcm39/genome/gencode"}) {
		t.Fatalf("decl = %+v, want overlays in Choices and Default, and the short names kept", d)
	}
	if got := d.ChoiceLabels(); got[0] != "human=grch38/genome/gencode" || got[2] != "grch38_grcm39/genome/gencode" {
		t.Errorf("labels = %v", got)
	}

	bound, err := Bind(decls, []string{"genome=mouse"}, "", nil)
	if err != nil || bound[0].Requested != "grcm39/genome/gencode" || bound[0].Source != FromFlag {
		t.Errorf("--slot genome=mouse: bound = %+v, err = %v", bound, err)
	}
	if bound, err = Bind(decls, nil, "", nil); err != nil || bound[0].Requested != "grch38/genome/gencode" || bound[0].Source != FromDefault {
		t.Errorf("the default: bound = %+v, err = %v", bound, err)
	}
	// The full name still works, and a short name the slot does not define is refused as any other overlay.
	if bound, err = Bind(decls, []string{"genome=grcm39/genome/gencode"}, "", nil); err != nil || bound[0].Requested != "grcm39/genome/gencode" {
		t.Errorf("the full name: bound = %+v, err = %v", bound, err)
	}
	if _, err = Bind(decls, []string{"genome=rat"}, "", nil); err == nil || !strings.Contains(err.Error(), "mouse=grcm39/genome/gencode") {
		t.Errorf("an unknown short name: err = %v, want it refused with the labels", err)
	}
}

func TestShortNamesRefuse(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"bad short name":   {"#SLOT: g choices=_mouse=a/b\n", "not a short name"},
		"written twice":    {"#SLOT: g choices=m=a/b,m=c/d\n", "written twice"},
		"overlay twice":    {"#SLOT: g choices=m=a/b,a/b\n", "a/b is listed twice"},
		"two short names":  {"#SLOT: g choices=m=a/b,n=a/b\n", "a/b is listed twice"},
		"name=version":     {"#SLOT: g choices=star=2.7.11b=x\n", "= introduces a short name"},
		"default= with =":  {"#SLOT: g default=a=b choices=a/b\n", "= introduces a short name"},
		"default unlisted": {"#SLOT: g default=rat choices=m=a/b\n", "is not one of choices="},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parse(t, "#!/bin/bash\n"+tc.text)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// A closed list completes a value against its own choices: the newest choice the value admits, or the newest the project pins.
func TestAClosedListCompletesAgainstItsChoices(t *testing.T) {
	decls, err := parse(t, "#!/bin/bash\n#SLOT: genome choices=human=grch38/genome/gencode,grcm39/genome/gencode\n#SLOT: r choices=r/4.5.1,r/4.4.3,r/4.4.2\n")
	if err != nil {
		t.Fatal(err)
	}
	bindR := func(value string, pinned func(string) bool) (string, error) {
		bound, err := Bind(decls, []string{"genome=human", "r=" + value}, "", pinned)
		if err != nil {
			return "", err
		}
		return bound[1].Requested, nil
	}
	for value, want := range map[string]string{"r/4.4.2": "r/4.4.2", "r/4.4": "r/4.4.3", "r/4": "r/4.5.1", "r": "r/4.5.1"} {
		if got, err := bindR(value, nil); err != nil || got != want {
			t.Errorf("r=%s: %q, %v; want %q", value, got, err, want)
		}
	}
	// A pinned choice wins over a newer one.
	pinned := func(o string) bool { return o == "r/4.4.2" }
	if got, err := bindR("r/4.4", pinned); err != nil || got != "r/4.4.2" {
		t.Errorf("r=r/4.4 with r/4.4.2 pinned: %q, %v", got, err)
	}
	if got, err := bindR("r", pinned); err != nil || got != "r/4.4.2" {
		t.Errorf("r=r with r/4.4.2 pinned: %q, %v", got, err)
	}
	// A value no choice answers is refused, naming the choices.
	if _, err := bindR("r/4.3", nil); err == nil || !strings.Contains(err.Error(), `slot "r" cannot be bound to r/4.3; it takes r/4.5.1, r/4.4.3, r/4.4.2`) {
		t.Errorf("r=r/4.3: err = %v", err)
	}
	// A data overlay is written in full: a shorter name completes to nothing.
	for _, value := range []string{"grch38", "grch38/genome", "hg19"} {
		if _, err := Bind(decls, []string{"genome=" + value, "r=r"}, "", nil); err == nil {
			t.Errorf("genome=%s was taken", value)
		}
	}
	// A list that ends in * takes any overlay as written.
	open, _ := parse(t, "#!/bin/bash\n#SLOT: genome choices=human=grch38/genome/gencode,*\n")
	if bound, err := Bind(open, []string{"genome=grch38/genome/gencode/49"}, "", nil); err != nil || bound[0].Requested != "grch38/genome/gencode/49" {
		t.Errorf("an open list: bound = %+v, err = %v", bound, err)
	}
}

// optional=true is for helpers. A script's slot is always bound, so the option is unknown there.
func TestOptionalIsForHelpersOnly(t *testing.T) {
	text := "#!/bin/bash\n#SLOT: extra optional=true desc=extra\n"
	_, err := parse(t, text)
	if err == nil || !strings.Contains(err.Error(), "unknown option optional=") ||
		!strings.Contains(err.Error(), "valid options are bin=, choices=, default=, desc=, env=, group=, max=, min=, sort=") {
		t.Fatalf("a script: err = %v, want optional refused as an unknown option", err)
	}
	decls, err := parseHelper(t, text)
	if err != nil || len(decls) != 1 || !decls[0].Optional {
		t.Errorf("a helper: decls = %+v, err = %v, want an optional slot", decls, err)
	}
}

const groupScript = "#!/bin/bash\n" +
	"#SLOT: genome group=species default=human choices=human=grch38/genome/gencode,mouse=grcm39/genome/gencode\n" +
	"#SLOT: star_index group=species default=human choices=human=grch38/star/2.7.11b/gencode47-151,mouse=grcm39/star/2.7.11b/gencodeM36-151\n"

func TestGroupDeclarationsAreChecked(t *testing.T) {
	const choices = " choices=human=grch38/genome/gencode,mouse=grcm39/genome/gencode"
	for name, tc := range map[string]struct{ text, want string }{
		"bad name":                    {"#SLOT: a group=2bad" + choices, "not a group name"},
		"no choices":                  {"#SLOT: a group=g", "needs choices="},
		"a choice with no short name": {"#SLOT: a group=g choices=human=grch38/genome/gencode,grcm39/genome/gencode", "short name on every choice"},
		"group is a slot":             {"#SLOT: g\n#SLOT: a group=g" + choices, "also the slot"},
		"different short names":       {"#SLOT: a group=g" + choices + "\n#SLOT: b group=g choices=human=grch38/x/1,rat=rn7/x/1", "lists the short names"},
		"default on one only":         {"#SLOT: a group=g default=human" + choices + "\n#SLOT: b group=g" + choices, "both have a default= or both have none"},
		"defaults differ":             {"#SLOT: a group=g default=human" + choices + "\n#SLOT: b group=g default=mouse" + choices, "defaults must have one short name"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parse(t, "#!/bin/bash\n"+tc.text+"\n"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	if decls, err := parse(t, groupScript); err != nil || len(decls) != 2 || decls[0].Group != "species" {
		t.Fatalf("a valid group: %+v, %v", decls, err)
	}
	if _, err := parseHelper(t, groupScript); err == nil || !strings.Contains(err.Error(), "unknown option group=") {
		t.Fatalf("a helper read group=: %v", err)
	}
}

func TestBindGroup(t *testing.T) {
	decls, err := parse(t, groupScript)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Bind(decls, []string{"species=mouse"}, "", nil)
	if err != nil || got[0].Requested != "grcm39/genome/gencode" || got[1].Requested != "grcm39/star/2.7.11b/gencodeM36-151" || got[0].Source != FromGroup {
		t.Fatalf("species=mouse: %+v, %v", got, err)
	}
	if got, err = Bind(decls, nil, "", nil); err != nil || got[0].Requested != "grch38/genome/gencode" || got[1].Source != FromDefault {
		t.Fatalf("defaults: %+v, %v", got, err)
	}
	if got, err = Bind(decls, []string{"genome=grch38/genome/gencode", "star_index=mouse"}, "", nil); err != nil || got[0].Source != FromFlag {
		t.Fatalf("every slot written: %+v, %v", got, err)
	}
	for name, tc := range map[string]struct {
		values []string
		want   string
	}{
		"group with its slot": {[]string{"species=mouse", "genome=mouse"}, `group "species" is written with its slot genome`},
		"one slot only":       {[]string{"genome=mouse"}, `slot genome is written but star_index, in group "species", is not`},
		"group twice":         {[]string{"species=mouse", "species=human"}, `group "species" is bound twice`},
		"not a short name":    {[]string{"species=grcm39/genome/gencode"}, `group "species" takes human, mouse`},
		"unknown":             {[]string{"nope=x"}, `no slot or group "nope" is declared; the script declares genome, star_index, species (group)`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Bind(decls, tc.values, "", nil); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestGroupValues(t *testing.T) {
	decls, _ := parse(t, groupScript)
	mouse := map[string]string{"genome": "grcm39/genome/gencode", "star_index": "grcm39/star/2.7.11b/gencodeM36-151"}
	if got := GroupValues(decls, mouse); got["species"] != "mouse" {
		t.Errorf("both on mouse: %v", got)
	}
	for name, overlays := range map[string]map[string]string{
		"disagree": {"genome": "grcm39/genome/gencode", "star_index": "grch38/star/2.7.11b/gencode47-151"},
		"outside":  {"genome": "my/custom", "star_index": "grch38/star/2.7.11b/gencode47-151"},
		"unbound":  {},
	} {
		if got := GroupValues(decls, overlays); len(got) != 0 {
			t.Errorf("%s: group has a value: %v", name, got)
		}
	}
}

func TestListedNamesTheDefaultThenEachChoice(t *testing.T) {
	for _, tc := range []struct {
		decl Decl
		want []string
	}{
		{Decl{Default: "a/1", Choices: []string{"b/2", "c/3"}}, []string{"a/1", "b/2", "c/3"}},
		{Decl{Choices: []string{"b/2"}}, []string{"b/2"}},
		{Decl{Default: "a/1"}, []string{"a/1"}},
		{Decl{}, nil},
	} {
		if got := tc.decl.Listed(); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: Listed() = %v, want %v", tc.decl, got, tc.want)
		}
	}
}

// min= and max= bound the release a slot takes: the default and every choice must be releases in range.
func TestASlotRange(t *testing.T) {
	decls, err := parse(t, "#!/bin/bash\n#SLOT: star default=star/2.7.11b min=2.5 bin=STAR\n#SLOT: r choices=r/4.5.1,r/4.4.3,* max=4.5\n")
	if err != nil {
		t.Fatal(err)
	}
	star, r := decls[0], decls[1]
	if star.Range() != "min=2.5" || r.Range() != "max=4.5" {
		t.Errorf("ranges = %q, %q", star.Range(), r.Range())
	}
	for overlay, want := range map[string]bool{"star/2.7.11b": true, "star/2.5.0": true, "star/2.4.2": false, "grch38/genome/gencode": false, "a.sqf": false} {
		if got := star.InRange(overlay); got != want {
			t.Errorf("InRange(%s) = %v, want %v", overlay, got, want)
		}
	}

	lettered, err := parse(t, "#!/bin/bash\n#SLOT: fermi2 default=fermi2/r204 min=r190\n")
	if err != nil {
		t.Fatal(err)
	}
	for overlay, want := range map[string]bool{"fermi2/r204": true, "fermi2/r190": true, "fermi2/r170": false, "fermi2/1.2": false} {
		if got := lettered[0].InRange(overlay); got != want {
			t.Errorf("InRange(%s) = %v, want %v", overlay, got, want)
		}
	}

	for name, text := range map[string]string{
		"a default outside":     "#SLOT: star default=star/2.4.2 min=2.5\n",
		"a choice outside":      "#SLOT: r choices=r/4.6.1,r/4.5.1 max=4.5\n",
		"a data choice":         "#SLOT: g choices=grch38/genome/gencode min=1\n",
		"a floor above ceiling": "#SLOT: star min=3 max=2\n",
	} {
		if _, err := parse(t, "#!/bin/bash\n"+text); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}

	// A value outside the range, or a file, is refused when bound. One outside the list carries the range to resolve.
	if _, err := Bind(decls, []string{"star=star/2.4"}, "", nil); err == nil || !strings.Contains(err.Error(), "star/2.4 is outside min=2.5") {
		t.Errorf("star=star/2.4: err = %v", err)
	}
	if _, err := Bind(decls, []string{"star=star.sqf"}, "", nil); err == nil || !strings.Contains(err.Error(), "is a file") {
		t.Errorf("star=star.sqf: err = %v", err)
	}
	bound, err := Bind(decls, []string{"star=star/2.7", "r=r/4.4.3"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Every 2.7.x is above 2.5, so the floor is left out, as a #DEP: refuses a bound outside the family.
	if got := bound[0].Request(); got != "star/2.7" {
		t.Errorf("star=star/2.7: Request = %q", got)
	}
	if bound, err := Bind(decls, []string{"star=star", "r=r/4.4.3"}, "", nil); err != nil || bound[0].Request() != "star min=2.5" {
		t.Errorf("star=star: Request = %q, %v", bound[0].Request(), err)
	}
	if bound, err := Bind(decls, []string{"star=star/2", "r=r/4.4.3"}, "", nil); err != nil || bound[0].Request() != "star/2 min=2.5" {
		t.Errorf("star=star/2: Request = %q, %v", bound[0].Request(), err)
	}
	// Every request is a #DEP: declaration whose range admits some version.
	for _, value := range []string{"star", "star/2", "star/2.7", "star/2.5", "star/2.7.11b"} {
		bound, err := Bind(decls, []string{"star=" + value, "r=r/4.4.3"}, "", nil)
		if err != nil {
			t.Fatalf("star=%s: %v", value, err)
		}
		dep, err := module.ParseDep(bound[0].Request())
		if err == nil {
			err = dep.CheckRange()
		}
		if err != nil {
			t.Errorf("star=%s: Request %q: %v", value, bound[0].Request(), err)
		}
	}
	if got := bound[1].Request(); got != "r/4.4.3" {
		t.Errorf("a listed choice carries no range: Request = %q", got)
	}
}

// A value fits a range when some version of its family does.
func TestCheckValueFamily(t *testing.T) {
	decls, err := parse(t, "#!/bin/bash\n#SLOT: star min=2.5 max=2.7\n")
	if err != nil {
		t.Fatal(err)
	}
	for value, ok := range map[string]bool{"star": true, "star/2": true, "star/2.7": true, "star/2.7.11b": true, "star/2.5": true,
		"star/2.4": false, "star/2.8": false, "star/3": false, "star/1": false} {
		if err := decls[0].CheckValue(value); (err == nil) != ok {
			t.Errorf("CheckValue(%s) = %v, want ok %v", value, err, ok)
		}
	}
}

// A slot value completes against the choices as written, then under the distro, and a value written under the distro reaches a bare choice.
func TestCompleteCrossesTheDistro(t *testing.T) {
	for _, c := range []struct {
		choices     []string
		value, want string
	}{
		{[]string{"ubuntu24/r/4.5.3", "ubuntu24/r/4.4.3"}, "r/4.4", "ubuntu24/r/4.4.3"},
		{[]string{"ubuntu24/r/4.5.3", "ubuntu24/r/4.4.3"}, "r", "ubuntu24/r/4.5.3"},
		{[]string{"r/4.5.3", "r/4.4.3"}, "ubuntu24/r/4.4.3", "r/4.4.3"},
		{[]string{"r/4.5.3", "r/4.4.3"}, "r/4.4", "r/4.4.3"},
		{[]string{"r/4.5.3", "r/4.4.3"}, "ubuntu22/r/4.4", ""},
	} {
		got, found := Decl{Choices: c.choices}.Complete(c.value, "ubuntu24", nil)
		if got != c.want || found != (c.want != "") {
			t.Errorf("%v %q = %q, %v; want %q", c.choices, c.value, got, found, c.want)
		}
	}
}

// A project pins a distro overlay by its whole name, and that pin prefers the bare choice it answers.
func TestCompletePrefersAPinUnderTheDistro(t *testing.T) {
	d := Decl{Choices: []string{"r/4.5.3", "r/4.5.1"}}
	for pin, want := range map[string]string{
		"ubuntu24/r/4.5.1": "r/4.5.1",
		"ubuntu22/r/4.5.1": "r/4.5.3", // another distro's pin says nothing here
	} {
		got, _ := d.Complete("r/4.5", "ubuntu24", func(overlay string) bool { return overlay == pin })
		if got != want {
			t.Errorf("pinned %s: r/4.5 = %q, want %q", pin, got, want)
		}
	}
}

// type= on a slot goes with each name it resolves, listed or bound. A file is as written.
func TestASlotType(t *testing.T) {
	decls, err := parse(t, "#!/bin/bash\n#SLOT: r type=os default=r/4.4.3 choices=r/4.4.3,./r.sqf,*\n")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := decls[0].Declarations(), []string{"r/4.4.3 type=os", "r/4.4.3 type=os", "./r.sqf"}; !slices.Equal(got, want) {
		t.Errorf("Declarations() = %v, want %v", got, want)
	}
	for value, want := range map[string]string{"r=r/4.4.3": "r/4.4.3 type=os", "r=r/4.5": "r/4.5 type=os", "r=./r.sqf": "./r.sqf"} {
		bound, err := Bind(decls, []string{value}, "", nil)
		if err != nil || bound[0].Request() != want {
			t.Errorf("%s: Request() = %v, %v, want %q", value, bound, err, want)
		}
	}
	if _, err := parse(t, "#!/bin/bash\n#SLOT: ref type=data min=1\n"); err == nil {
		t.Error("type=data with min= was accepted")
	}
}

const perDistroR = "#SLOT: r distro=ubuntu22 default=r/4.4.3 choices=r/4.4.3,r/4.3.3\n" +
	"#SLOT: r distro=ubuntu24 default=new choices=new=r/4.6.1,r/4.5.3,*\n"

func TestASlotWithALinePerDistroBindsTheLineOfTheDistro(t *testing.T) {
	decls, err := parseHelper(t, perDistroR)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ distro, value, want string }{
		{"ubuntu22", "", "ubuntu22/r/4.4.3"},
		{"ubuntu24", "", "ubuntu24/r/4.6.1"},
		{"ubuntu24", "new", "ubuntu24/r/4.6.1"},
		{"ubuntu24", "r/4.5", "ubuntu24/r/4.5"}, // the list is open, so a value is taken as typed
		{"ubuntu22", "r/4.3", "ubuntu22/r/4.3.3"},
		{"ubuntu22", "r", "ubuntu22/r/4.4.3"},
		{"ubuntu22", "ubuntu22/r/4.3.3", "ubuntu22/r/4.3.3"},
		{"ubuntu24", "r/4.2.0", "ubuntu24/r/4.2.0"},
		{"ubuntu24", "posit-r/4.5", "posit-r/4.5"}, // a module the line does not list
	} {
		var values []string
		if tc.value != "" {
			values = []string{"r=" + tc.value}
		}
		bound, err := Bind(decls, values, tc.distro, nil)
		if err != nil || len(bound) != 1 || bound[0].Requested != tc.want {
			t.Errorf("%s %q: %+v, %v, want %s", tc.distro, tc.value, bound, err, tc.want)
		}
	}
	_, err = Bind(decls, []string{"r=r/4.6.1"}, "ubuntu22", nil)
	if want := `slot "r" cannot be bound to r/4.6.1; on ubuntu22 it takes r/4.4.3, r/4.3.3`; err == nil || err.Error() != want {
		t.Errorf("a release of another distro: %v, want %s", err, want)
	}
}

func TestASlotWithNoLineForTheDistro(t *testing.T) {
	for _, tc := range []struct {
		name, text, distro string
		values             []string
		want               string // "" when the slot is left empty
	}{
		{"required", perDistroR, "ubuntu26", nil, `slot "r" has no line for ubuntu26`},
		{"typed", perDistroR, "ubuntu26", []string{"r=r/4.6.1"}, `slot "r" has no line for ubuntu26, so it cannot be bound to r/4.6.1`},
		{"no distro set", perDistroR, "", nil, "no default_distro is set"},
		{"optional", "#SLOT: gl distro=ubuntu24 optional=true choices=gl/3.1\n", "ubuntu26", nil, ""},
		{"optional typed", "#SLOT: gl distro=ubuntu24 optional=true choices=gl/3.1\n", "ubuntu26", []string{"gl=gl/3.1"}, "has no line for ubuntu26"},
		{"optional on one line", "#SLOT: gl distro=ubuntu22 choices=gl/3.0\n#SLOT: gl distro=ubuntu24 optional=true choices=gl/3.1\n", "ubuntu26", nil, "has no line for ubuntu26"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decls, err := parseHelper(t, tc.text)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := Bind(decls, tc.values, tc.distro, nil)
			if tc.want == "" {
				if err != nil || len(bound) != 1 || bound[0].Bound() {
					t.Errorf("%+v, %v, want the slot left empty", bound, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestADistroLineIsChecked(t *testing.T) {
	for text, want := range map[string]string{
		"#SLOT: r distro=a/b choices=r/1":                                            "is not a distro name",
		"#SLOT: r distro=ubuntu24":                                                   "distro= needs choices=",
		"#SLOT: r distro=ubuntu24 choices=ubuntu24/r/4":                              "ubuntu24/r/4 is not NAME/VERSION",
		"#SLOT: r distro=ubuntu24 choices=r/1\n#SLOT: r choices=r/2":                 "needs it on both",
		"#SLOT: r choices=r/2\n#SLOT: r distro=ubuntu24 choices=r/1":                 "needs it on both",
		"#SLOT: r distro=ubuntu24 choices=r/1\n#SLOT: r distro=ubuntu24 choices=r/2": "already declared for ubuntu24 on line 1",
	} {
		if _, err := parseHelper(t, text+"\n"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", text, err, want)
		}
	}
	if _, err := parse(t, "#SLOT: r distro=ubuntu24 choices=r/4\n"); err == nil {
		t.Error("a run script's slot took distro=")
	}
}

// An open list offers what is installed as a user writes it, and no name the line would read as another overlay.
func TestOptionsOfADistroLine(t *testing.T) {
	decls, err := parseHelper(t, "#SLOT: r distro=ubuntu24 bin=/usr/bin/R choices=r/4.6.1,*\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := Options(decls[0], map[string][]string{"r/4.9": {"/none.sqf"}}); !slices.Equal(got, []string{"r/4.6.1"}) {
		t.Errorf("options = %v", got)
	}
}

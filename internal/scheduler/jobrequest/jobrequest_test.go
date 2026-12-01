package jobrequest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// runHeader is the job part of a run script's header.
type runHeader struct {
	RunResources
	Control
}

func decode(t *testing.T, text string) (Request, error) {
	t.Helper()
	var h runHeader
	err := notation.DecodeHeader([]byte(text), &h)
	return Request{Resources: h.RunResources, Control: h.Control}, err
}

// Each header reads its value and its line, and a header is read as a person types it: a bare size is GiB, the first number of a time is hours.
func TestPartsReadEachHeader(t *testing.T) {
	r, err := decode(t, "#!/bin/bash\n#NCPU: 8 ## threads\n#MEM: 1.5\n#TIME: 1-12\n#GPU: a100:2\n#NAME: align\n#OUTPUT: logs/%j a.out\n#PARTITION: short\n#ACCOUNT: lab\n")
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.Resources.Choose(Subjects{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Ncpu != 8 || c.Mem != 1536 || time.Duration(c.Time) != 36*time.Hour || c.Gpu == nil || *c.Gpu != (GPU{Type: "a100", Count: 2}) {
		t.Errorf("chosen = %+v", c)
	}
	if c.Lines["#NCPU"] != 2 || c.Lines["#GPU"] != 5 || len(c.Lines) != 4 || len(c.Conditions) != 0 {
		t.Errorf("lines = %v, conditions = %v", c.Lines, c.Conditions)
	}
	ctl := r.Control
	if ctl.Name.Value != "align" || ctl.Output.Text != "logs/%j a.out" || ctl.Output.Line != 7 || ctl.Partition.Value != "short" || ctl.Account.Value != "lab" || ctl.Error.Line != 0 {
		t.Errorf("control = %+v", ctl)
	}
	if !r.Requests() {
		t.Error("a script with job headers is not a job")
	}
	if r, _ := decode(t, "#!/bin/bash\necho\n"); r.Requests() {
		t.Error("a script with no job header is a job")
	}
}

// A value that does not read is refused with its key and line, every one at once, and an empty value is refused.
func TestPartsRefuseABadValue(t *testing.T) {
	_, err := decode(t, "#NCPU: many\n#MEM: 4G\n#TIME: soon\n#GPU: a100:0\n#NCPU: 0\n#MEM:\n#NAME: two words\n#PARTITION:\n#MEM: 8G genome=x\n")
	for _, want := range []string{"#NCPU on line 1", "#TIME on line 3", "#GPU on line 4", "#NCPU on line 5", "#MEM on line 6", "#NAME on line 7", "#PARTITION on line 8", "#MEM on line 9"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q refused", err, want)
		}
	}
	if !errors.Is(err, notation.ErrOption) {
		t.Errorf("err = %v, want genome= refused as an option", err)
	}
}

// What Check refuses when a script is read: a condition on an undeclared name, and two lines of one header with no condition.
func TestCheckRefusesWhatCannotBeChosen(t *testing.T) {
	r, err := decode(t, "#MEM: 8G slot.ref=human\n#MEM: 9G slot.refgenome=x\n#TIME: 2\n#TIME: 3\n#NCPU: 2 slot.ref=mouse\n#NCPU: 4\n")
	if err != nil {
		t.Fatal(err)
	}
	err = r.Resources.Check([]string{"genome", "ref"})
	for _, want := range []string{"#MEM on line 2: slot.refgenome", "#TIME on line 4: it is written on line 3 too"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "line 1") || strings.Contains(err.Error(), "#NCPU") {
		t.Errorf("err = %v, want a group name and a fallback beside a condition taken", err)
	}
}

const conditional = "#!/bin/bash\n" +
	"#NCPU: 8\n" +
	"#MEM: 40G\n" +
	"#MEM: 56G slot.genome=grch38 slot.star_index=regex:^grch38/star/\n" +
	"#MEM: 48G slot.star_index=grch38\n" +
	"#MEM: 44G slot.star_index=grcm39,mm10\n" +
	"#TIME: 4h\n" +
	"#TIME: 8h slot.genome=grch38,grcm39\n"

func TestChooseTakesTheFirstMatchingLine(t *testing.T) {
	r, err := decode(t, conditional)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		bound map[string]string
		mem   int64
		time  time.Duration
		line  int
		why   string
	}{
		"two subjects":     {map[string]string{"genome": "grch38/genome/gencode/49", "star_index": "grch38/star/2.7"}, 56 << 10, 8 * time.Hour, 4, "genome matched grch38, star_index matched regex:^grch38/star/"},
		"one subject":      {map[string]string{"genome": "grcm39/genome/gencode", "star_index": "grch38/star/2.7"}, 48 << 10, 8 * time.Hour, 5, "star_index matched grch38"},
		"a list":           {map[string]string{"genome": "x", "star_index": "mm10/star/2.7"}, 44 << 10, 4 * time.Hour, 6, "star_index matched mm10"},
		"nothing matched":  {map[string]string{"genome": "x", "star_index": "y"}, 40 << 10, 4 * time.Hour, 3, "no condition matched"},
		"slots unbound":    {nil, 40 << 10, 4 * time.Hour, 3, "no condition matched"},
		"a slot is absent": {map[string]string{"genome": "grch38/genome"}, 40 << 10, 8 * time.Hour, 3, "no condition matched"},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := r.Resources.Choose(Subjects{Bound: tc.bound})
			if err != nil {
				t.Fatal(err)
			}
			if int64(c.Mem) != tc.mem || time.Duration(c.Time) != tc.time || c.Ncpu != 8 {
				t.Errorf("mem %d, time %v, cpus %d", c.Mem, time.Duration(c.Time), c.Ncpu)
			}
			if c.Lines["#MEM"] != tc.line {
				t.Errorf("#MEM chose line %d, want %d", c.Lines["#MEM"], tc.line)
			}
			var mem Condition
			for _, cond := range c.Conditions {
				if cond.Key == "#MEM" {
					mem = cond
				}
			}
			if mem.Because != tc.why || mem.Value != units.Size(tc.mem).String() {
				t.Errorf("condition = %+v, want %s because %q", mem, units.Size(tc.mem), tc.why)
			}
		})
	}
}

func TestChooseRefusesAHeaderNoLineAnswers(t *testing.T) {
	text := "#MEM: 40G slot.star_index=grch38\n#MEM: 32G slot.star_index=grcm39\n#NCPU: 2\n"
	r, err := decode(t, text)
	if err != nil {
		t.Fatal(err)
	}
	for name, bound := range map[string]map[string]string{
		"another index": {"star_index": "hg19/star/2.7"},
		"unbound":       nil,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := r.Resources.Choose(Subjects{Bound: bound})
			if err == nil || !strings.Contains(err.Error(), "#MEM on line 1, 2: no line matches") ||
				!strings.Contains(err.Error(), "add a #MEM line with no condition") {
				t.Fatalf("err = %v", err)
			}
			if bound != nil && !strings.Contains(err.Error(), "star_index is hg19/star/2.7") {
				t.Errorf("err = %v, want it to say what the slot is bound to", err)
			}
			if bound == nil && !strings.Contains(err.Error(), "star_index is not bound") {
				t.Errorf("err = %v, want it to say the slot is not bound", err)
			}
		})
	}
	r, _ = decode(t, text+"#MEM: 8G\n")
	if _, err := r.Resources.Choose(Subjects{}); err != nil {
		t.Errorf("with an unconditional line: %v", err)
	}
}

// A conditional header a flag sets is not chosen, so it is not refused for matching nothing.
func TestChooseSkipsAHeaderAFlagSets(t *testing.T) {
	r, err := decode(t, "#MEM: 32G slot.star_index=grcm39\n#NCPU: 2\n")
	if err != nil {
		t.Fatal(err)
	}
	subjects := Subjects{Bound: map[string]string{"star_index": "grch38/star/2.7"}}
	if _, err := r.Resources.Choose(subjects); err == nil {
		t.Fatal("a header that matches nothing was accepted")
	}
	subjects.Skip = []string{"#MEM"}
	c, err := r.Resources.Choose(subjects)
	if err != nil {
		t.Fatalf("a header a flag sets was refused: %v", err)
	}
	if c.Mem != 0 || len(c.Conditions) != 0 || c.Ncpu != 2 {
		t.Errorf("chosen = %+v, want #MEM skipped", c)
	}
}

// A condition value that does not read is refused when the line is read.
func TestPartsRefuseABadCondition(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"bad regex":        {"#MEM: 8G slot.genome=regex:(\n", "invalid condition"},
		"empty list entry": {"#MEM: 8G slot.genome=a,,b\n", "an entry is empty"},
		"same slot twice":  {"#MEM: 8G slot.genome=a slot.genome=b\n", "twice"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decode(t, tc.text); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// A recipe's resources read one line each, refuse a condition, and become the request the scheduler takes.
func TestResourcesReadOneLineEach(t *testing.T) {
	var h struct{ Resources }
	if err := notation.DecodeHeader([]byte("#NCPU: 4\n#MEM: 8G\n"), &h); err != nil {
		t.Fatal(err)
	}
	c, err := h.Request().Resources.Choose(Subjects{})
	if err != nil || c.Ncpu != 4 || c.Mem != 8192 || c.Time != 0 || c.Lines["#MEM"] != 2 || !h.Set() {
		t.Errorf("chosen = %+v, %v", c, err)
	}
	for _, text := range []string{"#MEM: 8G slot.genome=x\n", "#MEM: 8G\n#MEM: 9G\n"} {
		if err := notation.DecodeHeader([]byte(text), &h); err == nil {
			t.Errorf("%q was read", text)
		}
	}
}

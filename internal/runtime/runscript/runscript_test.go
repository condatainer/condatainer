package runscript

import (
	"slices"
	"strings"
	"testing"
)

const alignScript = `#!/bin/bash
#DESC: align reads to a reference
#DEP: samtools/1.22
#DEP: samtools/1 min=1.10
#DEP: ./overlays/tools.sqf
#SLOT: genome group=ref choices=human=grch38/genome/gencode/49,mouse=grcm39/genome/gencode/M38 default=human env=GENOME_FASTA desc='reference genome'
#SLOT: index group=ref choices=human=grch38/star/2.7.11b/gencode49-101,mouse=grcm39/star/2.7.11b/gencodeM38-101 default=human
#BIND: $SCRATCH/reads:/reads
#WRITABLE:
#NCPU: 16
#MEM: 48G slot.ref=human
#MEM: 32G
#TIME: 4h
#PARTITION: short
#AUTOUPDATE: samtools source=conda query=bioconda::samtools

STAR --genomeDir "$STAR_INDEX_DIR"
#DEP: after/1.0
`

// A run header reads its own headers, passes over the scheduler's, and ignores a line after the first command.
func TestParseReadsARunScript(t *testing.T) {
	h, err := Parse("align.sh", []byte(alignScript))
	if err != nil {
		t.Fatal(err)
	}
	if h.Desc != "align reads to a reference" || !h.Writable || h.Fakeroot {
		t.Errorf("header = %+v", h)
	}
	if want := []string{"samtools/1.22", "samtools/1 min=1.10", "./overlays/tools.sqf"}; !slices.Equal(h.DepValues(), want) {
		t.Errorf("deps = %v, want %v, the name repeated and the file as written", h.DepValues(), want)
	}
	if h.Deps[0].Line != 3 || h.Deps[2].Path == "" {
		t.Errorf("deps = %+v, want lines kept and the file as a path", h.Deps)
	}
	if len(h.Slots) != 2 || h.Slots[0].Group != "ref" || h.Slots[0].Desc != "reference genome" {
		t.Errorf("slots = %+v", h.Slots)
	}
	if !slices.Equal(h.Binds, []string{"$SCRATCH/reads:/reads"}) {
		t.Errorf("binds = %v, want $SCRATCH kept as written", h.Binds)
	}
}

// What a run header refuses names the script and the line.
func TestParseRefuses(t *testing.T) {
	for text, want := range map[string]string{
		"#SLOTS: genome":                         "#SLOTS on line 2",
		"#SOURCE: ref url=https://x.org/a":       "#SOURCE on line 2",
		"#TODO: pin the index":                   "#TODO on line 2",
		"#DEP: samtools optional=true":           "unknown option optional=",
		"#DEP: samtools/1.22 min=1.10":           "min=1.10 is outside samtools/1.22",
		"#DEP: ./tools.sqf max=2":                "takes no min= or max=",
		"#SLOT: genome choices=a/b strict=false": "unknown option strict=",
		"#SLOT: genome optional=true":            "unknown option optional=",
		"#WRITABLE: yes":                         "a flag is written bare, or as true",
		"#DESC: one\n#DESC: two":                 "written on line 2 too",
		"#BIND:":                                 "a bind is required",
	} {
		_, err := Parse("job.sh", []byte("#!/bin/bash\n"+text+"\necho\n"))
		if err == nil || !strings.HasPrefix(err.Error(), "job.sh: ") || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want job.sh and %q", text, err, want)
		}
	}
}

// An unknown header's refusal lists the headers a run script reads, so a typo shows beside the key it meant.
func TestParseListsTheHeadersItReads(t *testing.T) {
	_, err := Parse("job.sh", []byte("#!/bin/bash\n#SLOTS: genome\n"))
	if err == nil || !strings.Contains(err.Error(), "#DESC, #DEP, #SLOT, #BIND, #WRITABLE, #FAKEROOT") {
		t.Errorf("err = %v, want the headers read listed", err)
	}
}

// What did read is returned with the error, for a caller that reports and goes on.
func TestParseReturnsWhatItReadWithTheError(t *testing.T) {
	h, err := Parse("job.sh", []byte("#!/bin/bash\n#DEP: samtools/1.22\n#DEP: bad optional=true\n#SLOT: genome default=a/g/1\n"))
	if err == nil || !slices.Equal(h.DepValues(), []string{"samtools/1.22"}) || len(h.Slots) != 1 {
		t.Errorf("header = %+v, err = %v, want the good lines kept", h, err)
	}
}

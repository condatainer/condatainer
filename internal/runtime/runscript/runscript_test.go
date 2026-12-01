package runscript

import (
	"os"
	"path/filepath"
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
	if r := h.Job.Resources; len(r.Mem) != 2 || r.Mem[0].Line != 11 || len(r.Mem[0].Slots) != 1 || len(r.Ncpu) != 1 || h.Job.Control.Partition.Value != "short" {
		t.Errorf("job = %+v, want the resource lines with the group's condition and the partition", h.Job)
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
		"#MEM: lots":                             "#MEM on line 2",
		"#MEM: 8G slot.genome=grch38":            "slot.genome: the script declares no slot or group genome",
		"#NAME: a\n#NAME: b":                     "#NAME on line 3: invalid header: it is written on line 2 too",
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
	if err == nil || !strings.Contains(err.Error(), "#DESC, #DEP, #SLOT, #BIND, #NCPU, #MEM, #TIME, #GPU, #NAME, #OUTPUT, #ERROR, #PARTITION, #ACCOUNT, #WRITABLE, #FAKEROOT") {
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

// ReadMounts refuses only a problem of #DEP: or #SLOT:, and leaves the rest for run.
func TestReadMountsRefusesOnlyWhatTheScriptMounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.sh")
	write := func(text string) {
		if err := os.WriteFile(path, []byte("#!/bin/bash\n"+text+"echo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("#DEP: samtools/1.22\n#MEM: lots\n#BIND:\n#NCPU: 2 slot.genome=x\n#DEPS: typo\n")
	h, err := ReadMounts(path)
	if err != nil || !slices.Equal(h.DepValues(), []string{"samtools/1.22"}) {
		t.Errorf("header = %+v, err = %v, want the #DEP: read and the rest left for run", h, err)
	}
	if _, err := Read(path); err == nil {
		t.Error("Read took the problems ReadMounts leaves")
	}
	for _, text := range []string{"#DEP: samtools optional=true\n", "#SLOT: genome optional=true\n", "#SLOT: genome group=Bad choices=a/b/c\n", "#DEP: samtools/1.22 min=1.10\n"} {
		write(text)
		if _, err := ReadMounts(path); err == nil {
			t.Errorf("%q: a problem of what the script mounts was taken", text)
		}
	}
}

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/runtime/mount/mounttest"
)

func TestSlotValuesKeepsOnlyChosenSlots(t *testing.T) {
	got := slotValues(map[string]string{"genome": " grch38/genome/gencode ", "index": "", "annotation": "g/47"})
	if want := []string{"annotation=g/47", "genome=grch38/genome/gencode"}; !slices.Equal(got, want) {
		t.Errorf("slotValues = %v, want %v", got, want)
	}
	if slotValues(nil) != nil {
		t.Errorf("no slots chosen = %v, want nil", slotValues(nil))
	}
}

// The page offers the choices of a closed list, and for a slot with no list the installed overlays that export what it needs.
func TestHandleHelperSlotsListsTheOverlaysThatFit(t *testing.T) {
	images := t.TempDir()
	mounttest.Image(t, images, "grch38/genome/gencode", []meta.EnvVar{{Key: "GENOME_FASTA", Value: "{prefix}/g.fa"}})
	mounttest.Image(t, images, "grcm39/genome/gencode", []meta.EnvVar{{Key: "GENOME_FASTA", Value: "{prefix}/m.fa"}})
	mounttest.Image(t, images, "grch38/gtf/gencode/47", []meta.EnvVar{{Key: "ANNOTATION_GTF", Value: "{prefix}/a.gtf"}})

	scripts := t.TempDir()
	script := "#!/bin/bash\n#SLOT: genome env=GENOME_FASTA desc=genome\n#SLOT: annotation default=grch38/gtf/gencode/47 choices=grch38/gtf/gencode/47 desc=annotation\n"
	if err := os.WriteFile(filepath.Join(scripts, "viewer"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := config.GlobalDataPaths
	config.GlobalDataPaths.ImagesDirs = []string{images}
	config.GlobalDataPaths.HelperScriptsDirs = []string{scripts}
	t.Cleanup(func() { config.GlobalDataPaths = prev })

	rec := httptest.NewRecorder()
	(&srv{}).handleHelperSlots(rec, httptest.NewRequest(http.MethodGet, "/api/helpers/viewer/slots", nil), "viewer")
	var got []slotValue
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	if len(got) != 2 || got[0].Name != "genome" || got[1].Name != "annotation" {
		t.Fatalf("slots = %+v", got)
	}
	if want := []string{"grcm39/genome/gencode", "grch38/genome/gencode"}; !slices.Equal(sorted(got[0].Options), sorted(want)) {
		t.Errorf("genome options = %v, want the two genomes and not the annotation", got[0].Options)
	}
	if !slices.Equal(got[1].Options, []string{"grch38/gtf/gencode/47"}) || got[1].Default != "grch38/gtf/gencode/47" || !got[1].Strict {
		t.Errorf("annotation = %+v, want exactly its choices", got[1])
	}
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	slices.Sort(out)
	return out
}

// Of a slot with a line per distro, the page is given the line of the distro it names, and may save a choice of it.
func TestHandleHelperSlotsTakesTheLineOfTheDistro(t *testing.T) {
	scripts := t.TempDir()
	script := "#!/bin/bash\n#SLOT: r distro=ubuntu22 desc=R default=r/4.4.3 choices=r/4.4.3\n#SLOT: r distro=ubuntu24 default=r/4.6.1 choices=r/4.6.1,r/4.5.3\n"
	if err := os.WriteFile(filepath.Join(scripts, "perdistro"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := config.GlobalDataPaths
	config.GlobalDataPaths.ImagesDirs = []string{t.TempDir()}
	config.GlobalDataPaths.HelperScriptsDirs = []string{scripts}
	t.Cleanup(func() { config.GlobalDataPaths = prev })

	slots := func(distro string) []slotValue {
		rec := httptest.NewRecorder()
		(&srv{}).handleHelperSlots(rec, httptest.NewRequest(http.MethodGet, "/api/helpers/perdistro/slots?distro="+distro, nil), "perdistro")
		var got []slotValue
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 1 {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		return got
	}
	if got := slots("ubuntu24")[0]; got.Default != "r/4.6.1" || !slices.Equal(got.Options, []string{"r/4.6.1", "r/4.5.3"}) || got.NoLine != "" {
		t.Errorf("ubuntu24 = %+v", got)
	}
	if got := slots("ubuntu26")[0]; got.NoLine != "ubuntu26" || got.Description != "R" || len(got.Options) != 0 {
		t.Errorf("ubuntu26 = %+v", got)
	}
}

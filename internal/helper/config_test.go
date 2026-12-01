package helper

import (
	"slices"
	"testing"
)

// A saved mem or time is stored with its unit; any other key as given.
func TestNormalizeConfigValue(t *testing.T) {
	for _, c := range []struct{ key, in, want string }{
		{"mem", "16", "16G"},
		{"MEM", "1.5", "1536M"},
		{"mem", "16 GiB", "16G"},
		{"time", "12", "12h"},
		{"time", "1:30", "1h30m"},
		{"time", "1-12", "1d12h"},
		{"partition", "gpu", "gpu"},
	} {
		if got, err := NormalizeConfigValue(c.key, c.in); err != nil || got != c.want {
			t.Errorf("NormalizeConfigValue(%q, %q) = %q, %v; want %q", c.key, c.in, got, err, c.want)
		}
	}
	for _, c := range [][2]string{{"mem", "lots"}, {"mem", "0"}, {"time", "soon"}, {"time", "12:75"}} {
		if _, err := NormalizeConfigValue(c[0], c[1]); err == nil {
			t.Errorf("NormalizeConfigValue(%q, %q) is not an error", c[0], c[1])
		}
	}
}

// A saved slot choice names a declared slot, and a closed list takes a choice by its full or short name.
func TestCheckSlotConfig(t *testing.T) {
	decls := slotDecls(t, "#SLOT: R choices=r/4.5.1,old=r/4.4.3 desc=r\n#SLOT: ann choices=a/x,* desc=ann\n")
	for _, c := range [][2]string{{"slot.r", "r/4.5.1"}, {"slot.r", "old"}, {"slot.ann", "b/y"}, {"cpu", "4"}} {
		if err := CheckSlotConfig(decls, c[0], c[1]); err != nil {
			t.Errorf("CheckSlotConfig(%q, %q) = %v", c[0], c[1], err)
		}
	}
	ranged := slotDecls(t, "#SLOT: star min=2.5 bin=STAR desc=star\n")
	if err := CheckSlotConfig(ranged, "slot.star", "star/2.7.11b"); err != nil {
		t.Errorf("a release in range: %v", err)
	}
	if err := CheckSlotConfig(ranged, "slot.star", "star/2.4"); err == nil {
		t.Errorf("a release outside the range was saved")
	}
	for _, c := range [][2]string{{"slot.r", "r/4.2"}, {"slot.genome", "g"}} {
		if err := CheckSlotConfig(decls, c[0], c[1]); err == nil {
			t.Errorf("CheckSlotConfig(%q, %q) is not an error", c[0], c[1])
		}
	}
}

// A saved choice fills only a slot the values leave unbound.
func TestWithSavedSlots(t *testing.T) {
	decls := slotDecls(t, "#SLOT: R choices=r/4.5.1,r/4.4.3 desc=r\n#SLOT: ann choices=a/x,* desc=ann\n")
	saved := map[string]string{"slot.r": "r/4.4.3", "slot.ann": "a/x"}
	got := WithSavedSlots(decls, saved, []string{"ann=b/y"})
	if !slices.Equal(got, []string{"ann=b/y", "R=r/4.4.3"}) {
		t.Errorf("WithSavedSlots = %v", got)
	}
}

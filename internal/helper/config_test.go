package helper

import (
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/helper/helperscript"
)

// A saved mem or time is stored with its unit; any other key as given.
func TestNormalizeConfigValue(t *testing.T) {
	for _, c := range []struct{ key, in, want string }{
		{"mem", "16", "16G"},
		{"mem", "1.5", "1536M"},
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

// A saved key is a run setting, slot.NAME or param.NAME the helper declares, in its exact case, and its value one the slot or parameter takes.
func TestCheckConfigKey(t *testing.T) {
	h, err := helperscript.Parse("h", []byte("#SLOT: R choices=r/4.5.1,old=r/4.4.3 desc=r\n#SLOT: ann choices=a/x,* desc=ann\n"+
		"#SLOT: star min=2.5 bin=STAR desc=star\n#PARAM: auth default=github values=github,microsoft desc=x\n#PARAM: token optional=true desc=x\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{"cpu", "4"}, {"slot.R", "r/4.5.1"}, {"slot.R", "old"}, {"slot.ann", "b/y"},
		{"slot.star", "star/2.7.11b"}, {"param.auth", "microsoft"}, {"param.token", "anything"}} {
		if err := CheckConfigKey(h, c[0], c[1]); err != nil {
			t.Errorf("CheckConfigKey(%q, %q) = %v", c[0], c[1], err)
		}
	}
	for _, c := range [][2]string{{"CPU", "4"}, {"auth", "github"}, {"slot.r", "r/4.5.1"}, {"slot.R", "r/4.2"}, {"slot.genome", "g"},
		{"slot.star", "star/2.4"}, {"param.Auth", "github"}, {"param.auth", "gitlab"}, {"param.nope", "x"}} {
		if err := CheckConfigKey(h, c[0], c[1]); err == nil {
			t.Errorf("CheckConfigKey(%q, %q) is not an error", c[0], c[1])
		}
	}
}

// A saved choice fills only a slot the values leave unbound.
func TestWithSavedSlots(t *testing.T) {
	decls := slotDecls(t, "#SLOT: R choices=r/4.5.1,r/4.4.3 desc=r\n#SLOT: ann choices=a/x,* desc=ann\n")
	saved := map[string]string{"slot.R": "r/4.4.3", "slot.ann": "a/x"}
	got := WithSavedSlots(decls, saved, []string{"ann=b/y"})
	if !slices.Equal(got, []string{"ann=b/y", "R=r/4.4.3"}) {
		t.Errorf("WithSavedSlots = %v", got)
	}
}

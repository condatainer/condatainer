package helper

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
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
		{"cpu", "4", "4"},
		{"gpu", "a100:2", "a100:2"},
		{"partition", "gpu", "gpu"},
	} {
		if got, err := NormalizeConfigValue(c.key, c.in); err != nil || got != c.want {
			t.Errorf("NormalizeConfigValue(%q, %q) = %q, %v; want %q", c.key, c.in, got, err, c.want)
		}
	}
	for _, c := range [][2]string{{"mem", "lots"}, {"mem", "0"}, {"time", "soon"}, {"time", "12:75"},
		{"cpu", "abc"}, {"cpu", "0"}, {"cpu", "1.5"}, {"gpu", "0"}, {"gpu", "a100:x"}} {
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

// A saved value fills what the options leave empty, and what it filled is returned.
func TestApplySavedDefaultsFillsOnlyWhatIsEmpty(t *testing.T) {
	script := filepath.Join(t.TempDir(), "demo")
	text := "#!/bin/bash\n#PARAM: auth values=github,microsoft desc=login\n#PARAM: theme default=dark desc=colors\n#SLOT: r default=r/4.4 choices=r/4.4,r/4.5\n"
	if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	h, err := helperscript.Read(script)
	if err != nil {
		t.Fatal(err)
	}
	saved := map[string]string{
		"cpu": "8", "mem": "16G", "time": "2h", "account": "lab", "partition": "gpu",
		"param.auth": "github", "param.theme": "light", "slot.r": "r/4.5",
	}
	opts := RunOptions{
		Resources: &model.ResourceSpec{CpusPerRank: 2},
		Partition: "typed",
		Params:    map[string]string{"theme": "dark"},
	}
	used := ApplySavedDefaults(h, saved, &opts)

	if opts.Resources.CpusPerRank != 2 || opts.Resources.GetMemPerNodeMB() != 16*1024 || opts.Resources.Time != 2*time.Hour {
		t.Errorf("Resources = %+v, want cpu 2 (given), mem 16G, time 2h", opts.Resources)
	}
	if opts.Account != "lab" || opts.Partition != "typed" {
		t.Errorf("Account/Partition = %q/%q, want lab/typed", opts.Account, opts.Partition)
	}
	if opts.Params["auth"] != "github" || opts.Params["theme"] != "dark" {
		t.Errorf("Params = %v, want auth=github and the given theme=dark", opts.Params)
	}
	if want := []string{"r=r/4.5"}; !slices.Equal(opts.Slots, want) {
		t.Errorf("Slots = %v, want %v", opts.Slots, want)
	}
	slices.Sort(used)
	if want := []string{"account", "mem", "param.auth", "slot.r", "time"}; !slices.Equal(used, want) {
		t.Errorf("used = %v, want %v", used, want)
	}
}

// Nothing saved leaves the options as they were, with no resources made up.
func TestApplySavedDefaultsWithNothingSavedChangesNothing(t *testing.T) {
	var opts RunOptions
	if used := ApplySavedDefaults(helperscript.Header{}, nil, &opts); len(used) != 0 || opts.Resources != nil || opts.Params != nil {
		t.Errorf("used = %v, opts = %+v; want no change", used, opts)
	}
}

// Settings saved at the same moment are all kept.
func TestSettingsSavedAtOnceAreAllKept(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	keys := []string{"account", "partition", "slot.r", "param.port"}
	var wg sync.WaitGroup
	for _, key := range keys {
		wg.Go(func() {
			if err := SetHelperConfigKey("igv", key, "x"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if cfg, err := LoadHelperConfig("igv"); err != nil || len(cfg) != len(keys) {
		t.Errorf("saved %v, %v; want %v", cfg, err, keys)
	}
}

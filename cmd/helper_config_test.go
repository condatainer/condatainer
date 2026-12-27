package cmd

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/helper"
)

// Tab offers a command after the helper's name, and `helper config` knows each one it offers.
func TestHelperConfigKnowsWhatTabOffers(t *testing.T) {
	const unknown = "unknown config command"
	if err := runHelperConfig("igv", "", []string{"zz"}); err == nil || !strings.Contains(err.Error(), unknown) {
		t.Fatalf("zz: err = %v, want it unknown", err)
	}
	offered, _ := completeHelperConfig(helperConfigCmd, []string{"igv"}, "")
	if len(offered) == 0 {
		t.Fatal("nothing is offered after the name")
	}
	for _, word := range offered {
		if err := runHelperConfig("igv", "", []string{word}); err != nil && strings.Contains(err.Error(), unknown) {
			t.Errorf("%s is offered and not known: %v", word, err)
		}
	}
	if after, _ := completeHelperConfig(helperConfigCmd, []string{"igv", "path"}, ""); len(after) != 0 {
		t.Errorf("after the command: %v", after)
	}
}

// `remove` deletes one saved default and keeps the rest, and Tab offers the saved keys for it.
func TestHelperConfigRemove(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	saved := map[string]string{"cpu": "4", "mem": "8G", "slot.gone": "r/4.4"}
	if _, err := helper.UpdateHelperConfig("igv", func(cfg map[string]string) error { maps.Copy(cfg, saved); return nil }); err != nil {
		t.Fatal(err)
	}
	if keys, _ := completeHelperConfig(helperConfigCmd, []string{"igv", "remove"}, ""); !slices.Equal(keys, []string{"cpu", "mem", "slot.gone"}) {
		t.Errorf("offered %v", keys)
	}
	for _, args := range [][]string{{"remove", "cpu"}, {"rm", "slot.gone"}, {"remove", "time"}} {
		if err := runHelperConfig("igv", "", args); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	left, err := helper.LoadHelperConfig("igv")
	if err != nil || !maps.Equal(left, map[string]string{"mem": "8G"}) {
		t.Errorf("left %v, %v", left, err)
	}
}

func TestHelperConfigRefusesAnExtraWord(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, args := range [][]string{{"set", "cpu", "4", "8"}, {"get", "cpu", "mem"}} {
		if err := runHelperConfig("igv", "", args); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Errorf("%v: %v, want the usage", args, err)
		}
	}
	if saved, _ := helper.LoadHelperConfig("igv"); len(saved) != 0 {
		t.Errorf("saved %v", saved)
	}
}

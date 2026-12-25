package cmd

import (
	"strings"
	"testing"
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

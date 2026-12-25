package choice

import (
	"slices"
	"strings"
	"testing"
)

func TestSet(t *testing.T) {
	set := Set{{Name: "user", Short: "u"}, {Name: "cnt-root", Short: "r", Aliases: []string{"root"}}, {Name: "none"}}
	for text, want := range map[string]string{"user": "user", "U": "user", " root ": "cnt-root", "r": "cnt-root", "none": "none"} {
		if got, err := set.Parse(text); err != nil || got != want {
			t.Errorf("Parse(%q) = %q, %v, want %q", text, got, err, want)
		}
	}
	const shown = "u/user, r/cnt-root or none"
	for _, text := range []string{"", "use", "zz"} {
		if _, err := set.Parse(text); err == nil || !strings.Contains(err.Error(), shown) {
			t.Errorf("Parse(%q): err = %v, want the choices", text, err)
		}
	}
	if got := Of("a", "b", "c").String(); got != "a, b or c" {
		t.Errorf("Of = %q", got)
	}
	if got := set.Names(); !slices.Equal(got, []string{"user", "cnt-root", "none"}) {
		t.Errorf("Names() = %v", got)
	}
}

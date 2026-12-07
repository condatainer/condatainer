package notation

import (
	"slices"
	"testing"
)

func TestChangesOfGivesTheTableOfAHeadersDeclaration(t *testing.T) {
	if got := ChangesOf(changedFile{}, "#DEP"); len(got) == 0 || got[0].Name != "min" {
		t.Errorf("changes = %+v", got)
	}
	for _, key := range []string{"#DESCRIPTION", "#NOPE"} {
		if got := ChangesOf(changedFile{}, key); len(got) != 0 {
			t.Errorf("%s: changes = %+v", key, got)
		}
	}
}

func TestNamesListsWhatIsReadAndWhatIsAccountedFor(t *testing.T) {
	live, gone := Names(changedFile{})
	wantLive := []string{"#DEP", "#DEP loose=", "#DEP minimum=", "#DEP order=", "#DEP sort=", "#DESCRIPTION", "#TEST", "#TYPE"}
	wantGone := []string{"#DEP min=", "#DEP strict=", "#DESC", "#STRICT"}
	if !slices.Equal(live, wantLive) || !slices.Equal(gone, wantGone) {
		t.Errorf("live = %q, gone = %q", live, gone)
	}
}

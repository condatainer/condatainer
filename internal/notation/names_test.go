package notation

import (
	"slices"
	"testing"
)

func TestChangesOfGivesTheTableOfAHeadersDeclaration(t *testing.T) {
	if got := ChangesOf(changedFile{}, "#DEP"); len(got.Renamed) != 1 || got.Renamed[0].Old != "min" {
		t.Errorf("changes = %+v", got)
	}
	for _, key := range []string{"#DESCRIPTION", "#NOPE"} {
		if got := ChangesOf(changedFile{}, key); len(got.Renamed)+len(got.Retired) != 0 {
			t.Errorf("%s: changes = %+v", key, got)
		}
	}
}

func TestNamesListsWhatIsReadAndWhatIsAccountedFor(t *testing.T) {
	live, gone := Names(changedFile{})
	wantLive := []string{"#DEP", "#DEP loose=", "#DEP minimum=", "#DEP order=", "#DEP sort=", "#DESCRIPTION", "#TEST"}
	wantGone := []string{"#DEP min=", "#DEP strict=", "#DESC", "#STRICT"}
	if !slices.Equal(live, wantLive) || !slices.Equal(gone, wantGone) {
		t.Errorf("live = %q, gone = %q", live, gone)
	}
}

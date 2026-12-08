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

// A name is dated by its own addition or by the rename that brought it.
func TestDatedListsTheNamesWithARelease(t *testing.T) {
	got := Dated(addedFile{})
	for _, name := range []string{"#DEP min=", "#DEP slot.*=", "#DEP version=", "#MOUNT", "#ROUTE"} {
		if !slices.Contains(got, name) {
			t.Errorf("%s is not dated: %q", name, got)
		}
	}
	for _, name := range []string{"#DEP", "#DEP max=", "#KIND"} {
		if slices.Contains(got, name) {
			t.Errorf("%s is dated: %q", name, got)
		}
	}
}

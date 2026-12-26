package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/lifecycle"
)

func TestAvailStatus(t *testing.T) {
	old := lifecycle.Client
	t.Cleanup(func() { lifecycle.Client = old })
	lifecycle.Client = "1.1.0"

	plain, newer := helper.RemoteScriptEntry{}, helper.RemoteScriptEntry{MinVersion: "1.2.0"}
	item := func(a helper.UpgradeAction) helper.UpgradeItem { return helper.UpgradeItem{Name: "svc", Action: a} }
	for _, tc := range []struct {
		offer helper.RemoteScriptEntry
		plan  []helper.UpgradeItem
		want  string
	}{
		{plain, nil, ""},
		{newer, nil, "needs CNT 1.2.0"},
		{plain, []helper.UpgradeItem{item(helper.UpgradeCurrent)}, "added"},
		{plain, []helper.UpgradeItem{item(helper.UpgradeCurrent), item(helper.UpgradeReplace)}, "newer"},
		{newer, []helper.UpgradeItem{item(helper.UpgradeNewer)}, "newer needs CNT 1.2.0"},
		{newer, []helper.UpgradeItem{item(helper.UpgradeCurrent)}, "added"},
	} {
		if got := availStatus("svc", tc.offer, tc.plan); got != tc.want {
			t.Errorf("availStatus(%+v, %+v) = %q, want %q", tc.offer, tc.plan, got, tc.want)
		}
	}
}

// The columns line up, the status column goes when nothing has one, and only a terminal cuts a description.
func TestWriteAvail(t *testing.T) {
	long := "a description that is far too long for a narrow terminal"
	rows := []availRow{{"cloudcli", "newer", long}, {"igv", "", "Viewer"}, {"x", "added", ""}}
	for _, tc := range []struct {
		rows  []availRow
		width int
		want  string
	}{
		{rows, 0, "  cloudcli  newer  " + long + "\n  igv              Viewer\n  x         added\n"},
		{rows, 44, "  cloudcli  newer  a description that is fa…\n  igv              Viewer\n  x         added\n"},
		{rows, 10, "  cloudcli  newer  a description that …\n  igv              Viewer\n  x         added\n"},
		{[]availRow{{"igv", "", "Viewer"}, {"xfce4", "", "Desktop"}}, 0, "  igv    Viewer\n  xfce4  Desktop\n"},
	} {
		var got strings.Builder
		writeAvail(&got, tc.rows, tc.width)
		if got.String() != tc.want {
			t.Errorf("width %d:\n%q\nwant\n%q", tc.width, got.String(), tc.want)
		}
	}
}

func TestHelperAvailFailsWithNothingToList(t *testing.T) {
	writeRecipeSource(t)
	for _, tc := range []struct {
		args []string
		want error
	}{{nil, errNoHelpers}, {[]string{"nosuch"}, errNoHelpersMatch}} {
		if err := listOffers(t.Context(), tc.args); !errors.Is(err, tc.want) {
			t.Errorf("helper avail %v = %v, want %v", tc.args, err, tc.want)
		}
	}
}

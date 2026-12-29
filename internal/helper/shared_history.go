package helper

import (
	"maps"
	"slices"
	"time"

	"github.com/condatainer/condatainer/internal/helper/helperhistory"
	"github.com/condatainer/condatainer/internal/runtime/mount"
)

// RecordUsed records that name was run at location (project-root-relative,
// slash-separated) with its required and added overlays and the overlay each
// slot mounted, in root's shared history.
func RecordUsed(root, name, location string, required, overlays []string, slots map[string]string) error {
	return helperhistory.RecordUsed(root, name, location, required, overlays, slots)
}

// ReuseOption is a recorded combination as a launch can apply it.
//   - It holds no parameter: the shared history is the project's, and a parameter changes nothing that is mounted.
type ReuseOption struct {
	Overlays []string          `json:"overlays"`
	Slots    map[string]string `json:"slots,omitempty"`
	LastUsed time.Time         `json:"last_used"`
}

// ListReusable returns the combinations recorded for name at location that have something to apply, newest first.
//   - Something to apply is added overlays, or slots the helper still declares.
//   - Combinations that apply the same overlays and slots are one, with the newest time.
func ListReusable(root, name, location string, decls []mount.Decl, distro string) ([]ReuseOption, error) {
	used, err := helperhistory.ListUsed(root, name, location)
	if err != nil {
		return nil, err
	}
	var out []ReuseOption
	for _, u := range used {
		slots := FilterSlots(decls, u.Slots, distro)
		if len(u.Overlays) == 0 && len(slots) == 0 {
			continue
		}
		same := func(o ReuseOption) bool {
			return slices.Equal(o.Overlays, u.Overlays) && maps.Equal(o.Slots, slots)
		}
		if slices.ContainsFunc(out, same) {
			continue
		}
		overlays := u.Overlays
		if overlays == nil {
			overlays = []string{}
		}
		out = append(out, ReuseOption{Overlays: overlays, Slots: slots, LastUsed: u.LastUsed})
	}
	return out, nil
}

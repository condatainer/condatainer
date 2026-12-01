package mount

import "sort"

// Placed is an overlay file and the line of the header that declares it.
type Placed struct {
	Line int
	Path string
}

// InHeaderOrder lists the files of placed in the order their lines are written.
//   - Within a type, a later overlay is mounted above an earlier one and wins a file both hold, so the order a script writes its #DEP: and #SLOT: lines in decides which one wins.
//   - It is a stable sort by line, so files of one line keep their order, and an entry with no path is left out.
func InHeaderOrder(placed []Placed) []string {
	sorted := make([]Placed, 0, len(placed))
	for _, p := range placed {
		if p.Path != "" {
			sorted = append(sorted, p)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Line < sorted[j].Line })
	out := make([]string, len(sorted))
	for i, p := range sorted {
		out[i] = p.Path
	}
	return out
}

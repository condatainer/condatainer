package notation

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// List is a comma list in the order written. A trailing `*` makes it open: any other entry is also accepted.
//   - An empty entry is refused.
//   - A `*` is refused when it is not last, and when it is the only entry.
type List struct {
	Entries []string
	Open    bool
}

// UnmarshalText reads a list written with no quotes, split at its commas.
func (l *List) UnmarshalText(b []byte) error { return l.UnmarshalList(strings.Split(string(b), ",")) }

// UnmarshalList reads a list already split into its entries.
func (l *List) UnmarshalList(entries []string) error {
	text := strings.Join(entries, ",")
	var out List
	for i, e := range entries {
		switch {
		case e == "":
			return utils.Refuse(ErrValue, "%q has an empty entry", text)
		case e == "*" && i != len(entries)-1:
			return utils.Refuse(ErrValue, "%q has a * that is not last", text)
		case e == "*":
			out.Open = true
		default:
			out.Entries = append(out.Entries, e)
		}
	}
	if len(out.Entries) == 0 {
		return utils.Refuse(ErrValue, "%q lists no entry besides *", text)
	}
	*l = out
	return nil
}

// Values is the value list of #PH: and a helper #PARAM:: a List whose `lo-hi` entries expand in the direction written, so `50-22` counts down.
//   - A value written twice, by hand or by a range, is refused.
type Values struct {
	List
}

// Sort is the sort= of a value list: up or down, in version order. It declares the order the list keeps, and never reorders it.
type Sort string

const (
	SortUp   Sort = "up"
	SortDown Sort = "down"
)

// OutOfOrder returns the index of the first entry that breaks the order s declares, in version order, or -1 when the list keeps it.
//   - A list that declares no order keeps every order.
//   - A `*` that ends the list is not a value, and is passed over.
func (s Sort) OutOfOrder(entries []string) int {
	if n := len(entries); n > 0 && entries[n-1] == "*" {
		entries = entries[:n-1]
	}
	for i := 1; i < len(entries); i++ {
		c := utils.CompareVersions(entries[i-1], entries[i])
		if (s == SortUp && c > 0) || (s == SortDown && c < 0) {
			return i
		}
	}
	return -1
}

func (s *Sort) UnmarshalText(b []byte) error {
	switch v := Sort(b); v {
	case SortUp, SortDown:
		*s = v
		return nil
	}
	return utils.Accepting(utils.Refuse(ErrValue, "sort=%s is not an order", string(b)), "; the values are up and down")
}

var valueRange = regexp.MustCompile(`^(\d+)-(\d+)$`)

// UnmarshalText reads a value list written with no quotes, split at its commas.
func (v *Values) UnmarshalText(b []byte) error { return v.UnmarshalList(strings.Split(string(b), ",")) }

// UnmarshalList reads a value list already split into its entries.
func (v *Values) UnmarshalList(entries []string) error {
	var l List
	if err := l.UnmarshalList(entries); err != nil {
		return err
	}
	var out []string
	for _, e := range l.Entries {
		for _, value := range expandRange(e) {
			if slices.Contains(out, value) {
				return utils.Refuse(ErrValue, "%q lists %s twice", strings.Join(entries, ","), value)
			}
			out = append(out, value)
		}
	}
	*v = Values{List{Entries: out, Open: l.Open}}
	return nil
}

// expandRange turns `lo-hi` into every whole number between, in the direction written, or returns the entry.
func expandRange(entry string) []string {
	m := valueRange.FindStringSubmatch(entry)
	if m == nil {
		return []string{entry}
	}
	lo, _ := strconv.Atoi(m[1])
	hi, _ := strconv.Atoi(m[2])
	step := 1
	if lo > hi {
		step = -1
	}
	var out []string
	for n := lo; ; n += step {
		out = append(out, strconv.Itoa(n))
		if n == hi {
			return out
		}
	}
}

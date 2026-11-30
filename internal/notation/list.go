package notation

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// List is a comma list in the order written. A trailing `*` makes it open: any other entry is also accepted.
//   - An empty entry is refused.
//   - A `*` is refused when it is not last, and when it is the only entry.
type List struct {
	Entries []string
	Open    bool
}

func (l *List) UnmarshalText(b []byte) error {
	text := string(b)
	entries := strings.Split(text, ",")
	var out List
	for i, e := range entries {
		switch {
		case e == "":
			return fmt.Errorf("%w: %q has an empty entry", ErrValue, text)
		case e == "*" && i != len(entries)-1:
			return fmt.Errorf("%w: %q has a * that is not last", ErrValue, text)
		case e == "*":
			out.Open = true
		default:
			out.Entries = append(out.Entries, e)
		}
	}
	if len(out.Entries) == 0 {
		return fmt.Errorf("%w: %q lists no entry besides *", ErrValue, text)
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

func (s *Sort) UnmarshalText(b []byte) error {
	switch v := Sort(b); v {
	case SortUp, SortDown:
		*s = v
		return nil
	}
	return fmt.Errorf("%w: sort=%s; the values are up and down", ErrValue, string(b))
}

var valueRange = regexp.MustCompile(`^(\d+)-(\d+)$`)

func (v *Values) UnmarshalText(b []byte) error {
	var l List
	if err := l.UnmarshalText(b); err != nil {
		return err
	}
	var out []string
	for _, e := range l.Entries {
		for _, value := range expandRange(e) {
			if slices.Contains(out, value) {
				return fmt.Errorf("%w: %q lists %s twice", ErrValue, string(b), value)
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

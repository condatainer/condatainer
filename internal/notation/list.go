package notation

import (
	"errors"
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

// maxValues is how many values one list may hold, its ranges counted out.
const maxValues = 1000

// Values is the value list of #PH: and a helper #PARAM:: a List whose `first..last` entries count through the whole numbers in the direction written, so `50..22` counts down.
//   - A value written twice, by hand or by a range, is refused.
//   - A list of more than maxValues is refused before it is counted out.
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

// UnmarshalText reads a value list written with no quotes, split at its commas.
func (v *Values) UnmarshalText(b []byte) error { return v.UnmarshalList(strings.Split(string(b), ",")) }

// UnmarshalList reads a value list already split into its entries.
func (v *Values) UnmarshalList(entries []string) error {
	var l List
	if err := l.UnmarshalList(entries); err != nil {
		return err
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range l.Entries {
		values, err := expandRange(e, maxValues-len(out))
		if err != nil {
			return err
		}
		for _, value := range values {
			if seen[value] {
				return utils.Refuse(ErrValue, "%q lists %s twice", strings.Join(entries, ","), value)
			}
			seen[value] = true
			out = append(out, value)
		}
	}
	*v = Values{List{Entries: out, Open: l.Open}}
	return nil
}

// expandRange turns `first..last` into every whole number between, in the direction written. Any other entry is one value.
//   - An entry is a range when both sides of its `..` start with a digit, so a text such as `../data` is a value.
//   - An end that is not a whole number, has a leading zero or is too large is refused, and so is an entry of more than room values.
func expandRange(entry string, room int) ([]string, error) {
	from, to, found := strings.Cut(entry, "..")
	if !found || !startsWithDigit(from) || !startsWithDigit(to) {
		if room < 1 {
			return nil, tooManyValues()
		}
		return []string{entry}, nil
	}
	first, err := rangeEnd(entry, from)
	if err != nil {
		return nil, err
	}
	last, err := rangeEnd(entry, to)
	if err != nil {
		return nil, err
	}
	step, steps := 1, last-first
	if steps < 0 {
		step, steps = -1, -steps
	}
	if steps >= room {
		return nil, tooManyValues()
	}
	out := make([]string, 0, steps+1)
	for i := 0; i <= steps; i++ {
		out = append(out, strconv.Itoa(first+i*step))
	}
	return out, nil
}

// FoldRanges writes each run of three or more whole numbers that count by one as `first..last`, and any other value as it is.
func FoldRanges(values []string) []string {
	number := func(i int) (int, bool) {
		n, err := strconv.Atoi(values[i])
		return n, err == nil && strconv.Itoa(n) == values[i]
	}
	var out []string
	for i := 0; i < len(values); {
		end, step := i, 0
		for end+1 < len(values) {
			a, okA := number(end)
			b, okB := number(end + 1)
			if !okA || !okB || (b-a != 1 && a-b != 1) || (step != 0 && b-a != step) {
				break
			}
			step = b - a
			end++
		}
		if end-i >= 2 {
			out = append(out, values[i]+".."+values[end])
		} else {
			out = append(out, values[i:end+1]...)
		}
		i = end + 1
	}
	return out
}

// rangeEnd reads one end of the range entry.
func rangeEnd(entry, end string) (int, error) {
	n, err := strconv.Atoi(end)
	switch {
	case errors.Is(err, strconv.ErrRange):
		return 0, utils.Refuse(ErrValue, "%s: %s is too large", entry, end)
	case err != nil:
		return 0, utils.Refuse(ErrValue, "%s: a range counts whole numbers, and %s is not one", entry, end)
	case strconv.Itoa(n) != end:
		return 0, utils.Refuse(ErrValue, "%s: %s has a leading zero", entry, end)
	}
	return n, nil
}

func tooManyValues() error {
	return utils.Refuse(ErrValue, "the list has more than %d values", maxValues)
}

func startsWithDigit(s string) bool { return s != "" && s[0] >= '0' && s[0] <= '9' }

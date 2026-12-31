package jobrequest

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// Subjects says which overlay each slot is bound to, so a conditional header can choose its line.
type Subjects struct {
	// Bound maps a slot to the exact name of its overlay, and a group to its short name. A name that is not in it is unbound and matches nothing.
	Bound map[string]string
	// Skip lists the headers a command-line flag already sets, such as #MEM for -m. No line of a conditional one is chosen, so none is refused for matching nothing.
	Skip []string
}

// Condition is how a header that has conditional lines was settled.
type Condition struct {
	Key   string
	Line  int
	Value string
	// Because names what matched: `genome matched grch38`, or `no condition matched` for the unconditional line.
	Because string
}

// Chosen is the value of each resource header, from the line chosen. A header that is not set is zero, or nil.
type Chosen struct {
	Nrank int
	Nnode int
	Ncpu  int
	Mem   units.Size
	Time  units.Duration
	Gpu   *GPU
	// Lines maps each header key that was set to the line chosen.
	Lines map[string]int
	// Conditions says how each header with conditional lines was settled.
	Conditions []Condition
}

// Choose gives the value of each resource header, choosing among its lines by the bound slots.
//   - The first conditional line whose slots all match wins, wherever it is written. The unconditional line is the fallback.
//   - A header whose conditional lines all fail and that has no unconditional line is refused, naming what each slot is bound to.
//   - A header in subjects.Skip that has a conditional line is not chosen.
func (r RunResources) Choose(subjects Subjects) (Chosen, error) {
	c := Chosen{Lines: map[string]int{}}
	var problems []error
	if v, ok, err := choose(&c, "#NRANK", r.Nrank, subjects); ok {
		c.Nrank = int(v)
	} else {
		problems = append(problems, err)
	}
	if v, ok, err := choose(&c, "#NNODE", r.Nnode, subjects); ok {
		c.Nnode = int(v)
	} else {
		problems = append(problems, err)
	}
	if v, ok, err := choose(&c, "#NCPU", r.Ncpu, subjects); ok {
		c.Ncpu = int(v)
	} else {
		problems = append(problems, err)
	}
	if v, ok, err := choose(&c, "#MEM", r.Mem, subjects); ok {
		c.Mem = v
	} else {
		problems = append(problems, err)
	}
	if v, ok, err := choose(&c, "#TIME", r.Time, subjects); ok {
		c.Time = v
	} else {
		problems = append(problems, err)
	}
	if v, ok, err := choose(&c, "#GPU", r.Gpu, subjects); ok {
		c.Gpu = &v
	} else {
		problems = append(problems, err)
	}
	return c, errors.Join(problems...)
}

// choose picks the line of one header and records it in c. ok is false when no line is chosen, with an error when one had to be.
func choose[T any](c *Chosen, key string, lines []SlotLine[T], subjects Subjects) (T, bool, error) {
	var zero T
	conditional := conditionalLines(lines)
	if len(lines) == 0 || len(conditional) > 0 && slices.Contains(subjects.Skip, key) {
		return zero, false, nil
	}
	var chosen, fallback *SlotLine[T]
	because := ""
	for i, l := range lines {
		if !l.conditional() {
			fallback = &lines[i]
			continue
		}
		if why, ok := l.matches(subjects); ok {
			chosen, because = &lines[i], why
			break
		}
	}
	if chosen == nil {
		if fallback == nil {
			return zero, false, noLineMatches(key, lines, subjects)
		}
		chosen = fallback
		if len(conditional) > 0 {
			because = "no condition matched"
		}
	}
	if len(conditional) > 0 {
		c.Conditions = append(c.Conditions, Condition{Key: key, Line: chosen.Line, Value: fmt.Sprint(chosen.Value), Because: because})
	}
	c.Lines[key] = chosen.Line
	return chosen.Value, true, nil
}

// matches reports whether every slot of the line is bound to a matching overlay, and what matched.
func (l SlotLine[T]) matches(subjects Subjects) (string, bool) {
	var because []string
	for _, name := range sortedKeys(l.Slots) {
		bound, ok := subjects.Bound[name]
		if !ok {
			return "", false
		}
		entry, ok := l.Slots[name].Match(bound)
		if !ok {
			return "", false
		}
		because = append(because, fmt.Sprintf("%s matched %s", name, entry))
	}
	return strings.Join(because, ", "), true
}

// noLineMatches is the error for a header whose conditional lines all fail and which has no unconditional line. It says what each slot the lines name is bound to.
func noLineMatches[T any](key string, lines []SlotLine[T], subjects Subjects) error {
	names := map[string]bool{}
	for _, l := range lines {
		for name := range l.Slots {
			names[name] = true
		}
	}
	var state []string
	for _, name := range sortedKeys(names) {
		if bound, ok := subjects.Bound[name]; ok {
			state = append(state, fmt.Sprintf("%s is %s", name, bound))
		} else {
			state = append(state, name+" is not bound")
		}
	}
	tried := make([]string, 0, len(lines))
	for _, n := range conditionalLines(lines) {
		tried = append(tried, fmt.Sprint(n))
	}
	return fmt.Errorf("%s on line %s: no line matches (%s); add a %s line with no condition for the other cases",
		key, strings.Join(tried, ", "), strings.Join(state, ", "), key)
}

func conditionalLines[T any](lines []SlotLine[T]) []int {
	var out []int
	for _, l := range lines {
		if l.conditional() {
			out = append(out, l.Line)
		}
	}
	return out
}

// Check refuses what Choose could never settle, so a script is refused when it is read.
//   - A condition names a slot or a group the script declares. declared lists them.
//   - A header has at most one line with no condition.
func (r RunResources) Check(declared []string) error {
	var problems []error
	for _, w := range r.conditions() {
		for _, name := range w.names {
			if !slices.Contains(declared, name) {
				problems = append(problems, notation.ErrorAt(w.key, w.line, "slot.%s: the script declares no slot or group %s", name, name))
			}
		}
	}
	first := map[string]int{}
	for _, w := range r.Written() {
		if w.Conditional {
			continue
		}
		if line, seen := first[w.Key]; seen {
			problems = append(problems, notation.ErrorAt(w.Key, w.Line, "it is written on line %d too with no condition, and one line with no condition is the fallback", line))
			continue
		}
		first[w.Key] = w.Line
	}
	return errors.Join(problems...)
}

type conditionNames struct {
	key   string
	line  int
	names []string
}

// conditions lists the slot names each conditional line names, in the order of Written.
func (r RunResources) conditions() []conditionNames {
	var out []conditionNames
	out = appendConditions(out, "#NRANK", r.Nrank)
	out = appendConditions(out, "#NNODE", r.Nnode)
	out = appendConditions(out, "#NCPU", r.Ncpu)
	out = appendConditions(out, "#MEM", r.Mem)
	out = appendConditions(out, "#TIME", r.Time)
	return appendConditions(out, "#GPU", r.Gpu)
}

func appendConditions[T any](out []conditionNames, key string, lines []SlotLine[T]) []conditionNames {
	for _, l := range lines {
		if l.conditional() {
			out = append(out, conditionNames{key: key, line: l.Line, names: sortedKeys(l.Slots)})
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

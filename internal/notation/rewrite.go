package notation

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Rewrite changes one word of a declaration of a header block.
type Rewrite struct {
	Line   int    // the line the header starts on, 1-based
	Option string // the option to write, or "" for the first word
	Value  string // what to write, as the line is to hold it, quotes included
	// Before and After say where an option the line lacks goes: before the option Before, else after the option After, else last.
	Before, After string
}

// Word returns the value of option, as written, of the declaration that starts on the 1-based line of text, and whether the line writes it.
// An option of "" gives the first word.
func Word(text []byte, line int, option string) (string, bool) {
	h, words, _, err := declarationAt(strings.Split(string(text), "\n"), line)
	if err != nil || h.Err != nil {
		return "", false
	}
	i := wordOf(words, option)
	if i < 0 {
		return "", false
	}
	if option == "" {
		return words[i], true
	}
	_, value, _ := strings.Cut(words[i], "=")
	return value, true
}

// Apply returns text with each rewrite made, and everything else as written.
//   - A word that was broken across lines is written on the line it started on.
//   - A line that is not the start of a header, or has no first word to replace, is refused.
func Apply(text []byte, rewrites []Rewrite) ([]byte, error) {
	lines := strings.Split(string(text), "\n")
	type splice struct {
		fromLine, fromCol, toLine, toCol, order int
		with                                    string
	}
	var splices []splice
	for order, r := range rewrites {
		h, words, pad, err := declarationAt(lines, r.Line)
		if err != nil {
			return nil, err
		}
		// start is where words[i] begins in h.Rest.
		start := func(i int) int {
			at := len(pad[0])
			for j := range i {
				at += len(words[j]) + len(pad[j+1])
			}
			return at
		}
		// add records that h.Rest[at:at+n] is replaced by with.
		add := func(at, n int, with string) error {
			fromLine, fromCol, first := h.locate(at, min(n, 1))
			toLine, toCol := fromLine, fromCol
			last := first
			if n > 0 {
				toLine, toCol, last = h.locate(at+n-1, 1)
				toCol++
			}
			if !first || !last {
				return fmt.Errorf("line %d: %s cannot be rewritten as it is wrapped", r.Line, h.Key)
			}
			splices = append(splices, splice{fromLine, fromCol, toLine, toCol, order, with})
			return nil
		}
		i := wordOf(words, r.Option)
		switch {
		case r.Option == "" && i < 0:
			err = fmt.Errorf("line %d: %s has no value to rewrite", r.Line, h.Key)
		case r.Option == "":
			err = add(start(i), len(words[i]), r.Value)
		case i >= 0:
			err = add(start(i), len(words[i]), r.Option+"="+r.Value)
		case wordOf(words, r.Before) > 0:
			// Just after the word before it, so it stays on that word's line when the header wraps.
			j := wordOf(words, r.Before)
			err = add(start(j-1)+len(words[j-1]), 0, " "+r.Option+"="+r.Value)
		default:
			j := len(words) - 1
			if k := wordOf(words, r.After); k > 0 {
				j = k
			}
			if j < 0 {
				err = fmt.Errorf("line %d: %s has no value to add an option to", r.Line, h.Key)
				break
			}
			err = add(start(j)+len(words[j]), 0, " "+r.Option+"="+r.Value)
		}
		if err != nil {
			return nil, err
		}
	}
	// From the end, so a splice does not move what an earlier one names. Two at one place keep their order.
	slices.SortStableFunc(splices, func(a, b splice) int {
		return cmp.Or(cmp.Compare(b.fromLine, a.fromLine), cmp.Compare(b.fromCol, a.fromCol), cmp.Compare(b.order, a.order))
	})
	for _, s := range splices {
		joined := lines[s.fromLine][:s.fromCol] + s.with + lines[s.toLine][s.toCol:]
		lines = slices.Replace(lines, s.fromLine, s.toLine+1, joined)
	}
	return []byte(strings.Join(lines, "\n")), nil
}

// declarationAt is the header that starts on the 1-based line, cut into its words.
func declarationAt(lines []string, line int) (h Layout, words, pad []string, err error) {
	for _, h := range Layouts(lines) {
		if h.First != line-1 {
			continue
		}
		if h.Err != nil {
			return h, nil, nil, h.Err
		}
		words, pad, _, err = Pieces(h.Rest)
		return h, words, pad, err
	}
	return Layout{}, nil, nil, fmt.Errorf("line %d: no header starts here", line)
}

// wordOf is the index of the word that writes option, or of the first word for "", or -1.
func wordOf(words []string, option string) int {
	if option == "" {
		if len(words) > 0 && !isOption(words[0]) {
			return 0
		}
		return -1
	}
	for i, w := range words {
		if i > 0 && strings.HasPrefix(w, option+"=") {
			return i
		}
	}
	return -1
}

package jobrequest

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var errEmpty = errors.New("no value is given")

// Text is a job header's text, such as a partition or a log path. A value written is never empty.
type Text string

func (t *Text) UnmarshalText(text []byte) error {
	if strings.TrimSpace(string(text)) == "" {
		return errEmpty
	}
	*t = Text(text)
	return nil
}

// Count is a number of CPUs, ranks or nodes, at least 1.
type Count int

func (c *Count) UnmarshalText(text []byte) error {
	n, err := strconv.Atoi(strings.TrimSpace(string(text)))
	if err != nil || n < 1 {
		return fmt.Errorf("%q is not a positive whole number", text)
	}
	*c = Count(n)
	return nil
}

// GPU is a GPU request. A Count with no Type is that many GPUs of any type.
type GPU struct {
	Type  string
	Count int
}

// ParseGPU reads a GPU request: "N", "TYPE" or "TYPE:N".
//   - "a100:2" is two a100s, "a100" is one, and "2" is two of any type.
//   - The type is lower-cased.
//   - A count below 1, a missing type before ':', or an empty request is an error.
func ParseGPU(s string) (GPU, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return GPU{}, fmt.Errorf("empty GPU request")
	}
	if typ, count, found := strings.Cut(s, ":"); found {
		typ = strings.TrimSpace(typ)
		if typ == "" {
			return GPU{}, fmt.Errorf("missing GPU type before ':' (expected TYPE:N, e.g. a100:2)")
		}
		n, err := strconv.Atoi(strings.TrimSpace(count))
		if err != nil || n <= 0 {
			return GPU{}, fmt.Errorf("invalid GPU count %q (expected TYPE:N, e.g. a100:2)", count)
		}
		return GPU{Type: strings.ToLower(typ), Count: n}, nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n <= 0 {
			return GPU{}, fmt.Errorf("GPU count must be > 0")
		}
		return GPU{Count: n}, nil
	}
	return GPU{Type: strings.ToLower(s), Count: 1}, nil
}

// String writes the request as ParseGPU reads it.
func (g GPU) String() string {
	if g.Type == "" {
		return strconv.Itoa(g.Count)
	}
	return g.Type + ":" + strconv.Itoa(g.Count)
}

func (g *GPU) UnmarshalText(text []byte) error {
	gpu, err := ParseGPU(string(text))
	if err != nil {
		return err
	}
	*g = gpu
	return nil
}

// NameChars describes what a job name may contain.
const NameChars = "letters, digits, '.', '_' and '-'"

var nameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// Name is a job name. A header's #NAME: and the --name flag share it.
type Name string

// ParseName returns name when it is a valid job name, else an error naming the allowed characters.
func ParseName(name string) (Name, error) {
	name = strings.TrimSpace(name)
	if !nameRe.MatchString(name) {
		return "", fmt.Errorf("%q is not a job name: use %s", name, NameChars)
	}
	return Name(name), nil
}

func (n *Name) UnmarshalText(text []byte) error {
	name, err := ParseName(string(text))
	if err != nil {
		return err
	}
	*n = name
	return nil
}

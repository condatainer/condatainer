package settings

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// kind owns how text is parsed and normalized for one type of key.
type kind struct {
	name    string
	list    bool
	parse   func(k *Key, text string) (string, error)
	accepts func(k *Key) string
	suggest func(k *Key) []string
	show    func(stored string) string // optional; the stored text is shown when nil
	usable  func(stored string) error  // optional; says why a valid value cannot be used in this process
}

func noSuggest(*Key) []string { return nil }

var boolKind = kind{
	name: "bool",
	parse: func(_ *Key, text string) (string, error) {
		b, err := strconv.ParseBool(text)
		if err != nil {
			return "", fmt.Errorf("%q is not a boolean: use true or false", text)
		}
		return strconv.FormatBool(b), nil
	},
	accepts: func(*Key) string { return "true or false" },
	suggest: func(*Key) []string { return []string{"true", "false"} },
}

func parseInt(k *Key, text string) (string, error) {
	n, err := strconv.Atoi(text)
	if err != nil {
		return "", fmt.Errorf("%q is not a whole number", text)
	}
	if k.opts.min != nil && n < *k.opts.min {
		return "", fmt.Errorf("%d is below the minimum %d", n, *k.opts.min)
	}
	if k.opts.max != nil && n > *k.opts.max {
		return "", fmt.Errorf("%d is above the maximum %d", n, *k.opts.max)
	}
	return strconv.Itoa(n), nil
}

func intAccepts(unit string) func(*Key) string {
	return func(k *Key) string {
		s := "a whole number" + unit
		switch {
		case k.opts.min != nil && k.opts.max != nil:
			s += fmt.Sprintf(" from %d to %d", *k.opts.min, *k.opts.max)
		case k.opts.min != nil:
			s += fmt.Sprintf(" of at least %d", *k.opts.min)
		case k.opts.max != nil:
			s += fmt.Sprintf(" of at most %d", *k.opts.max)
		}
		return s
	}
}

var intKind = kind{name: "int", parse: parseInt, accepts: intAccepts(""), suggest: noSuggest}
var daysKind = kind{
	name: "days", parse: parseInt, accepts: intAccepts(" of days"), suggest: noSuggest,
	show: func(stored string) string { return stored + "d" },
}

// memoryKind stores a size with its unit, as FormatSizeInput writes it, so a stored value never depends on what a bare number means.
var memoryKind = kind{
	name: "memory",
	parse: func(_ *Key, text string) (string, error) {
		mb, err := units.ParseSizeInput(text)
		if err != nil || mb <= 0 {
			return "", fmt.Errorf("%q is not a size: use 16 (GiB), 1.5G or 512M", text)
		}
		return units.FormatSizeInput(mb), nil
	},
	accepts: func(*Key) string { return "a size such as 16 (GiB), 1.5G or 512M" },
	suggest: noSuggest,
	show: func(stored string) string {
		mb, _ := units.ParseSizeInput(stored)
		return units.FormatSizeInput(mb)
	},
}

// walltimeKind stores a time with its units, as FormatDuration writes it, so a stored value never depends on what a bare number means.
var walltimeKind = kind{
	name: "walltime",
	parse: func(k *Key, text string) (string, error) {
		if k.opts.allowZero && strings.TrimSpace(text) == "0" {
			return "0", nil
		}
		d, err := units.ParseTimeInput(text)
		if err != nil || d <= 0 {
			return "", fmt.Errorf("%q is not a time: use 12 (hours), 12:30, 1-12:00:00 or 2h30m", text)
		}
		return units.FormatDuration(d), nil
	},
	accepts: func(k *Key) string {
		text := "a time such as 12 (hours), 12:30, 1-12:00:00 or 2h30m"
		if k.opts.allowZero {
			text += ", or 0"
		}
		return text
	},
	suggest: noSuggest,
	show: func(stored string) string {
		d, _ := units.ParseTimeInput(stored)
		return units.FormatDuration(d)
	},
}

var enumKind = kind{
	name: "enum",
	parse: func(k *Key, text string) (string, error) {
		if text == "" && k.opts.allowEmpty {
			return "", nil
		}
		for _, v := range k.opts.values {
			if strings.EqualFold(v, text) {
				return v, nil
			}
		}
		return "", fmt.Errorf("%q is not one of %s", text, strings.Join(k.opts.values, ", "))
	},
	accepts: func(k *Key) string { return "one of " + strings.Join(k.opts.values, ", ") },
	suggest: func(k *Key) []string { return k.opts.values },
}

var pathKind = kind{
	name: "path",
	parse: func(_ *Key, text string) (string, error) {
		if text == "" {
			return "", errors.New("the path is empty")
		}
		if !filepath.IsAbs(os.ExpandEnv(text)) {
			return "", fmt.Errorf("%q is not an absolute path", text)
		}
		return text, nil
	},
	accepts: func(*Key) string { return "an absolute path, with $VARIABLES expanded when used" },
	suggest: noSuggest,
	usable: func(stored string) error {
		_, err := utils.ExpandSet(stored, os.Getenv)
		return err
	},
}

var stringKind = kind{
	name: "string",
	parse: func(k *Key, text string) (string, error) {
		if text == "" && !k.opts.allowEmpty {
			return "", errors.New("the value is empty")
		}
		return text, nil
	},
	accepts: func(*Key) string { return "text" },
	suggest: noSuggest,
}

var listKind = kind{
	name: "list",
	list: true,
	parse: func(_ *Key, text string) (string, error) {
		if text == "" {
			return "", errors.New("the element is empty")
		}
		return text, nil
	},
	accepts: func(*Key) string { return "a list; replace it with config set or add an element with config append" },
	suggest: noSuggest,
}

// parseDays reads a stored Days value as a duration.
func parseDays(text string) time.Duration {
	n, _ := strconv.Atoi(text)
	return time.Duration(n) * 24 * time.Hour
}

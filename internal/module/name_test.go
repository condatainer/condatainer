package module

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckNameAccepts(t *testing.T) {
	for _, name := range []string{
		"samtools/1.22",
		"ubuntu24/r/4.6.1",
		"grch38/star/2.7.11b/gencode47-101",
		"grcm39/gtf/gencode/M36",
		"tool/v1.2.3-rc.1+build.5",
		"samtools",
		"r-base/4.4_1",
	} {
		if err := CheckName(name, false); err != nil {
			t.Errorf("CheckName(%q): %v", name, err)
		}
	}
}

func TestCheckNameRefuses(t *testing.T) {
	for name, want := range map[string]string{
		"":                      "empty name",
		"samtools/":             "empty part",
		"a//b":                  "empty part",
		"1tool/1.0":             "starts with a letter",
		"tool/.hidden":          "letter or a digit",
		"tool/-1":               "letter or a digit",
		"tool--1.0":             "--",
		"tool/3.10..3.11":       "..",
		"samtools/1.22>=1.10":   `'>'`,
		"samtools=1.22":         `'='`,
		"star 2.7":              `' '`,
		"tool/1.0,2.0":          `','`,
		"tool/1.0*":             `'*'`,
		"tool/1.0@abc":          `'@'`,
		"tool/{{version}}":      `'{'`,
		"tool/1!2.0":            `'!'`,
		"grch38/genome/gencodé": "non-ASCII",
		"über/1.0":              "non-ASCII",
		"tool/éclair":           "non-ASCII",
	} {
		err := CheckName(name, false)
		if !errors.Is(err, ErrInvalidName) || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckName(%q) = %v, want ErrInvalidName naming %s", name, err, want)
		}
	}
}

// A build recipe's names hold {{name}} tokens, filled before the name is used.
func TestCheckNameTakesTokens(t *testing.T) {
	for _, name := range []string{"star/{{star_version}}", "star/{{Version}}", "grch38/star/{{star_version}}/gencode{{gencode_version}}-{{read_length}}"} {
		if err := CheckName(name, true); err != nil {
			t.Errorf("CheckName(%q, tokens): %v", name, err)
		}
	}
	for _, name := range []string{"star/{2bit}", "star/{v", "star/v}", "star/{}"} {
		if err := CheckName(name, true); !errors.Is(err, ErrInvalidName) {
			t.Errorf("CheckName(%q, tokens) = %v, want ErrInvalidName", name, err)
		}
	}
}

func TestModuleTakesAnOverlayPath(t *testing.T) {
	var m Name
	if err := m.UnmarshalText([]byte("./overlays/env.img")); err != nil || m != "./overlays/env.img" {
		t.Errorf("Module = %q, %v; want the path as written", m, err)
	}
}

func TestVersionIsOnePart(t *testing.T) {
	var v Version
	if err := v.UnmarshalText([]byte("1.10")); err != nil || v != "1.10" {
		t.Errorf("Version = %q, %v", v, err)
	}
	for _, text := range []string{"", "1/2", "1.10>", "{{v}}"} {
		if err := v.UnmarshalText([]byte(text)); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Version(%q) = %v, want ErrInvalidName", text, err)
		}
	}
}

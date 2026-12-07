package recipe

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Arch is one architecture a #SOURCE: file is for.
//   - amd64 and arm64 name an architecture the recipe may be built on.
//   - noarch declares the file the same on every machine. Nothing can work that out by inspection, so portability must be declared.
type Arch string

const (
	ArchAMD64  Arch = "amd64"
	ArchARM64  Arch = "arm64"
	ArchNoarch Arch = "noarch"
)

// ErrUnsupportedArch reports a recipe that does not build on this machine's architecture.
var ErrUnsupportedArch = errors.New("recipe does not build on this architecture")

func joinArch(archs []Arch) string {
	names := make([]string, len(archs))
	for i, a := range archs {
		names[i] = string(a)
	}
	return strings.Join(names, " and ")
}

// Arches is the arch= list of a #SOURCE: line: amd64 and arm64, each at most once, or noarch alone.
type Arches []Arch

func (a *Arches) UnmarshalText(text []byte) error {
	var out Arches
	for _, word := range strings.Split(string(text), ",") {
		arch := Arch(word)
		switch {
		case arch != ArchAMD64 && arch != ArchARM64 && arch != ArchNoarch:
			return fmt.Errorf("%q is not an architecture; the values are noarch, or amd64 and arm64", word)
		case slices.Contains(out, arch):
			return fmt.Errorf("%s is listed twice", arch)
		}
		out = append(out, arch)
	}
	if slices.Contains(out, ArchNoarch) && len(out) > 1 {
		return errors.New("noarch is the same file everywhere, so it is listed alone")
	}
	*a = out
	return nil
}

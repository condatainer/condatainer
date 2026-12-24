package archive

import (
	"regexp"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/utils"
)

// Name is what the file name of an app says about it. A field the name does not settle is empty.
type Name struct {
	App     string
	Version string
	Arch    recipe.Arch
	// WeakArch reports that Arch comes from a word such as linux64, which counts only when no file beside this one names its CPU.
	WeakArch bool
	// OtherCPU is the word that names a CPU no recipe is built for.
	OtherCPU string
	// OtherSystem is the word that names a system other than Linux.
	OtherSystem string
	Linux       bool
	Musl        bool
}

var (
	archWords = map[string]recipe.Arch{
		"amd64": recipe.ArchAMD64, "x86_64": recipe.ArchAMD64, "x86-64": recipe.ArchAMD64, "x64": recipe.ArchAMD64,
		"arm64": recipe.ArchARM64, "aarch64": recipe.ArchARM64, "armv8": recipe.ArchARM64, "arm64v8": recipe.ArchARM64,
	}
	weakArchWords = []string{"linux64", "64bit"}
	otherCPUWords = []string{"arm", "armhf", "armel", "i386", "i686", "386", "x86", "riscv64", "ppc64le", "s390x"}
	otherCPUStart = []string{"armv5", "armv6", "armv7", "mips", "loong"}
	systemWords   = []string{
		"darwin", "macos", "osx", "apple", "windows", "win", "win32", "win64", "exe", "msi", "dmg",
		"freebsd", "openbsd", "netbsd", "android",
	}
	// platformWords say how a file was built and are no part of an app's name.
	platformWords = []string{"linux", "musl", "gnu", "unknown"}

	// word splits at -, _ and . and keeps x86_64 and x86-64 whole.
	word = regexp.MustCompile(`x86[_-]64|[^-_.]+`)
	// version is a number with a dot at the start of a word, and the pre-release that follows it.
	version = regexp.MustCompile(`(?i)(?:^|[-_.])v?(\d+(?:\.\d+)+[a-z]?\d*(?:[-_.]?(?:alpha|beta|rc|pre|preview|dev|nightly)(?:[-.]?\d+)*)?)(?:$|[-_.+])`)
	// suffix is the file extension of an archive or a program.
	suffix = regexp.MustCompile(`(?i)(?:\.tar)?\.(?:gz|tgz|xz|txz|zst|bz2|tbz|zip|tar|appimage)$`)
)

// ReadName reads the file name of an archive or a program.
func ReadName(file string) Name {
	base := suffix.ReplaceAllString(file, "")
	var n Name
	end := len(base)
	if m := version.FindStringSubmatchIndex(base); m != nil {
		n.Version, end = base[m[2]:m[3]], m[0]
	}
	lower := strings.ToLower(file)
	for _, at := range word.FindAllStringIndex(lower, -1) {
		// The first word is always the app's, as in win-tool.
		if n.read(lower[at[0]:at[1]]) && at[0] > 0 && at[0] < end {
			end = at[0]
		}
	}
	if n.OtherSystem != "android" && n.Linux {
		n.OtherSystem = ""
	}
	if n.Arch != "" && !n.WeakArch {
		n.OtherCPU = ""
	}
	n.App = strings.Trim(base[:end], "-_.")
	return n
}

// check refuses a file whose name says that it does not run on Linux, or on a CPU a recipe is built for.
func (n Name) check(file string) error {
	switch {
	case n.OtherSystem != "":
		return utils.Refuse(ErrSystem, "%s is for %s", file, n.OtherSystem)
	case n.OtherCPU != "":
		return utils.Refuse(ErrCPU, "%s is for %s", file, n.OtherCPU)
	}
	return nil
}

// CheckName refuses a file whose name says that it does not run on Linux on arch. It reads nothing but the name.
func CheckName(file string, arch recipe.Arch) error {
	n := ReadName(file)
	if err := n.check(file); err != nil {
		return err
	}
	return CheckArch(file, n.Arch, arch)
}

// CheckArch refuses a file for has on a machine that is arch. An empty has is a file that does not say.
func CheckArch(file string, has, arch recipe.Arch) error {
	if has != "" && has != arch {
		return utils.Refuse(ErrCPU, "%s is for %s, and this machine is %s", file, has, arch)
	}
	return nil
}

// read notes what one word says, and reports whether it names a system, a CPU or a C library.
func (n *Name) read(w string) bool {
	arch, known := archWords[w]
	switch {
	case known:
		if n.Arch == "" || n.WeakArch {
			n.Arch, n.WeakArch = arch, false
		}
	case slices.Contains(weakArchWords, w):
		if n.Arch == "" {
			n.Arch, n.WeakArch = recipe.ArchAMD64, true
		}
		n.Linux = n.Linux || w == "linux64"
	case slices.Contains(otherCPUWords, w), slices.ContainsFunc(otherCPUStart, func(s string) bool { return strings.HasPrefix(w, s) }):
		n.OtherCPU = w
	case slices.Contains(systemWords, w), strings.HasPrefix(w, "wasm"):
		if n.OtherSystem != "android" {
			n.OtherSystem = w
		}
	case slices.Contains(platformWords, w):
		n.Linux = n.Linux || w == "linux"
		n.Musl = n.Musl || w == "musl"
	default:
		return false
	}
	return true
}

// VersionOf is the version in a file name or a release tag, such as 0.180.0 in rust-v0.180.0. It is empty when text holds none.
func VersionOf(text string) string {
	if m := version.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

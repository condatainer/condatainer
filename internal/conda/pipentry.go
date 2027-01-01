package conda

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	// ErrPipLocal reports a pip entry that needs a file or folder of the host, which a build does not see.
	ErrPipLocal = errors.New("a build does not see the local path of a pip entry")
	// ErrPipEditable reports an editable package. pip keeps its files outside the environment.
	ErrPipEditable = errors.New("a build cannot keep an editable pip package")
)

// CheckPip refuses a Conda file whose pip packages need a file or folder of the host, with the way to install them instead.
//   - A requirements file or an archive at a link is fine, since pip downloads it.
func CheckPip(raw []byte) error {
	for _, entry := range append(pipEntries(raw), PipRequirements(raw)...) {
		m := pipFlags.FindStringSubmatch(entry)
		switch {
		case m == nil:
			if isLocalPip(entry) {
				return localPipError(entry)
			}
		case m[1] != "":
			if !isPipLink(m[3]) {
				return fmt.Errorf("%w: %s; list its packages under pip: instead", ErrPipLocal, entry)
			}
		case isPipLink(m[3]):
			return fmt.Errorf("%w: %s; remove the -e", ErrPipEditable, entry)
		default:
			return localPipError(entry)
		}
	}
	return nil
}

func localPipError(entry string) error {
	return fmt.Errorf("%w: %s; install it with `overlay create`, then use `overlay freeze`", ErrPipLocal, entry)
}

var (
	// pipFlags is an entry for a requirements file, the first group, or an editable package, the second. The third is what it names.
	pipFlags   = regexp.MustCompile(`^(?:(-r|--requirement)|(-e|--editable))[\s=]*(.*)$`)
	pipNamed   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\s*(?:\[[^\]]*\])?\s*@\s*(.+)$`)
	pipScheme  = regexp.MustCompile(`^(?:(?:git|hg|svn|bzr)\+)?([A-Za-z]+)://`)
	pipArchive = regexp.MustCompile(`\.(?:whl|zip|tgz|tar\.(?:gz|bz2|xz))$`)
)

// isPipLink reports whether target is an address on the network.
func isPipLink(target string) bool {
	m := pipScheme.FindStringSubmatch(target)
	return m != nil && !strings.EqualFold(m[1], "file")
}

// isLocalPip reports whether pip reads a requirement from the file system, as it does for anything that looks like a path or an archive.
func isLocalPip(requirement string) bool {
	if strings.HasPrefix(requirement, "-") {
		return false // an option, such as --extra-index-url
	}
	requirement, _, _ = strings.Cut(requirement, " #")
	requirement, _, _ = strings.Cut(requirement, ";")
	requirement = strings.TrimSpace(requirement)
	if m := pipNamed.FindStringSubmatch(requirement); m != nil {
		requirement = m[1]
	}
	if isPipLink(requirement) || strings.HasPrefix(requirement, "git+git@") {
		return false
	}
	return strings.HasPrefix(requirement, ".") || strings.Contains(requirement, "/") || pipArchive.MatchString(requirement)
}

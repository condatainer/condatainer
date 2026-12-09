package autoupdate

import (
	"fmt"
	"regexp"
	"strings"
)

// namedPatterns are the regex= names. Each matches a whole name, and a leading v is not part of the version.
var namedPatterns = map[string]string{
	"@int":        `^v?(\d+)$`,
	"@version":    `^v?(\d+(?:\.\d+)+)$`,
	"@semver":     `^v?(\d+\.\d+\.\d+)$`,
	"@semver-pre": `^v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)$`,
}

// Named reports whether a regex= is one of the names.
func Named(regex string) bool {
	_, ok := namedPatterns[regex]
	return ok
}

// CompileRegex reads a regex=, either a pattern or one of the names.
func CompileRegex(s string) (*regexp.Regexp, error) {
	if strings.HasPrefix(s, "@") {
		pattern, ok := namedPatterns[s]
		if !ok {
			return nil, fmt.Errorf("regex=%s is not @int, @version, @semver or @semver-pre", s)
		}
		s = pattern
	}
	rx, err := regexp.Compile(s)
	if err != nil {
		return nil, fmt.Errorf("regex= does not compile: %w", err)
	}
	return rx, nil
}

// DockerImage splits the query= of source=docker into its registry and repository. The registry is "" for Docker Hub.
//   - A first part with a '.' or a ':', or localhost, names a registry, and docker.io is Docker Hub.
//   - A Docker Hub image with no '/' is one of library/.
func DockerImage(query string) (registry, repository string) {
	first, rest, more := strings.Cut(query, "/")
	switch {
	case more && first == "docker.io":
		query = rest
	case more && (first == "localhost" || strings.ContainsAny(first, ".:")):
		return first, rest
	}
	if !strings.Contains(query, "/") {
		query = "library/" + query
	}
	return "", query
}

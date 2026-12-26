// Package coord checks what an OCI endpoint is named by and what a published artifact points back to: a repository coordinate, a source URL and an audience.
//
// It imports nothing of this project, so catalog, registry and the project lock check one rule.
package coord

import (
	"fmt"
	"strings"
)

// The audiences an endpoint declares: who can pull from it.
const (
	Public     = "public"
	Restricted = "restricted"
)

// ValidSourceURL reports whether raw is usable as org.opencontainers.image.source.
//   - Empty is valid and omits the annotation.
//   - It checks shape only: whether the repository exists cannot be answered offline.
//   - The scheme matters, because a registry links a package to a repository by exact URL match and anything else links nothing.
func ValidSourceURL(raw string) error {
	source := strings.TrimSpace(raw)
	if source == "" {
		return nil
	}
	if strings.ContainsAny(source, " \t\r\n") {
		return fmt.Errorf("source %q contains whitespace", source)
	}
	if !strings.HasPrefix(source, "https://") && !strings.HasPrefix(source, "http://") {
		return fmt.Errorf("source %q is not an http(s) URL", source)
	}
	return nil
}

// NormalizeRepository tidies an OCI repository coordinate such as ghcr.io/lab/cnt.
//   - A scheme and trailing slashes are dropped.
//   - It needs a host and a path, with no tag or digest. Docker Hub takes exactly user/repo.
func NormalizeRepository(coordinate string) (string, error) {
	coordinate = strings.TrimSpace(coordinate)
	coordinate = strings.TrimPrefix(coordinate, "oci://")
	coordinate = strings.TrimRight(coordinate, "/")
	host, path, found := strings.Cut(coordinate, "/")
	if coordinate == "" || strings.Contains(coordinate, "://") ||
		strings.ContainsAny(coordinate, " \t\r\n") || !found || host == "" || path == "" {
		return "", fmt.Errorf("%q must be a registry/repository coordinate, such as ghcr.io/lab/cnt", coordinate)
	}
	if strings.ContainsAny(path, "@:") {
		return "", fmt.Errorf("%q has a tag or digest; give the repository alone", coordinate)
	}
	if strings.EqualFold(host, "docker.io") && strings.Count(path, "/") != 1 {
		return "", fmt.Errorf("%q must be docker.io/<user>/<repo>: Docker Hub repositories have two parts", coordinate)
	}
	return coordinate, nil
}

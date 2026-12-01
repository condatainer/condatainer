package ui

import (
	"fmt"
	"strings"
)

// versionChoicesDisplay formats a newest-first full-patch list into grouped minor
// version summary strings: ["3.13.2","3.12.10","3.11.12"] →
// ["3.13(.2)", "3.12(.10)", "3.11(.12)"].
func versionChoicesDisplay(versions []string) []string {
	seen := map[string]bool{}
	var result []string
	for _, v := range versions {
		parts := strings.SplitN(v, ".", 3)
		if len(parts) < 2 {
			continue
		}
		minor := parts[0] + "." + parts[1]
		if !seen[minor] {
			seen[minor] = true
			if len(parts) == 3 {
				result = append(result, fmt.Sprintf("%s(.%s)", minor, parts[2]))
			} else {
				result = append(result, minor)
			}
		}
	}
	return result
}

package utils

import (
	"fmt"
	"os"
	"strings"
)

// ExpandSet replaces each $NAME and ${NAME} in text with what get returns for it.
//   - A variable that is unset or empty is an error, so $SCRATCH/x never becomes /x.
func ExpandSet(text string, get func(name string) string) (string, error) {
	var unset []string
	out := os.Expand(text, func(name string) string {
		v := get(name)
		if v == "" {
			unset = append(unset, "$"+name)
		}
		return v
	})
	if len(unset) > 0 {
		return "", fmt.Errorf("%s is not set", strings.Join(unset, ", "))
	}
	return out, nil
}

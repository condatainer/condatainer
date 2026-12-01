package helper

import (
	"os"

	"github.com/condatainer/condatainer/internal/helper/helperscript"
)

// ScriptDescription returns a helper script's #DESC: value, or "".
func ScriptDescription(scriptPath string) string {
	text, err := os.ReadFile(scriptPath)
	if err != nil {
		return ""
	}
	return descriptionOf(scriptPath, text)
}

// descriptionOf returns the #DESC: value of a helper script's text, or "". A header that does not read leaves the description that did.
func descriptionOf(path string, text []byte) string {
	h, _ := helperscript.Parse(path, text)
	return h.Desc
}

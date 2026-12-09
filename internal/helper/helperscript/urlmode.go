package helperscript

import (
	"strings"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// How a helper's link reaches its app.
const (
	URLModeSubdomain = "subdomain" // the app is served at the root of {id}.localhost
	URLModeStrip     = "strip"     // the app is served at /h/{id}/, and the proxy removes the prefix
	URLModeBase      = "base"      // the app is served at /h/{id}/, and the app is given the prefix
)

// URLMode is #URL_MODE: one of the three words, matched without case.
type URLMode string

func (m *URLMode) UnmarshalText(b []byte) error {
	switch w := strings.ToLower(strings.TrimSpace(string(b))); w {
	case URLModeSubdomain, URLModeStrip, URLModeBase:
		*m = URLMode(w)
		return nil
	}
	return utils.Accepting(utils.Refuse(notation.ErrValue, "%q is not a URL mode", b), "; the modes are "+URLModeSubdomain+", "+URLModeStrip+" and "+URLModeBase)
}

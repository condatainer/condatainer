package helper

import (
	"errors"
	"fmt"
)

// What the dashboard says about a helper with no path mode when links are path only.
//   - The label is the text of its disabled button, and the reason is its tooltip and its link box.
const (
	NoPathModeLabel  = "Not supported"
	NoPathModeReason = "This helper needs a web address of its own, and this dashboard has only one."
)

// ErrNoPathMode is a refusal at submit: links are path only, and the helper declares no path mode.
var ErrNoPathMode = errors.New("it needs a web address of its own, and this server has only one")

// resolveURLMode is the mode a run starts with, from the mode its helper declares and server.helper_url.
//   - It is read once, at submit. The mode decides how the app is launched, so the run keeps it.
//   - The landing URL of a browser plays no part. A path link is relative, so it holds on any host.
func resolveURLMode(name, declared string) (string, error) {
	switch HelperURL() {
	case HelperURLSubdomain:
		return URLModeSubdomain, nil
	case HelperURLPath:
		if !PathURLMode(declared) {
			return "", fmt.Errorf("helper %s: %w", name, ErrNoPathMode)
		}
	}
	if PathURLMode(declared) {
		return declared, nil
	}
	return URLModeSubdomain, nil
}

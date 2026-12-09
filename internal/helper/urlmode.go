package helper

import (
	"errors"
	"fmt"
)

// ErrNoPathMode is a refusal at submit: server.helper_url is path, and the helper declares no path mode.
var ErrNoPathMode = errors.New("server.helper_url is path, and the helper declares no #URL_MODE: strip or base")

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

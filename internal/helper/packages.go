package helper

import (
	"context"
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
)

// PackageVersions lists the versions conda offers for an #ENV_PACKAGE: package within its range, newest first.
//   - A package written with a channel is looked up there. Any other is looked up in the configured channels, as an install would.
//   - It asks anaconda.org, so it needs the network, as creating the overlay does.
func PackageVersions(ctx context.Context, p helperscript.Package) ([]string, error) {
	channels := conda.Channels()
	if channel, _, ok := strings.Cut(p.Spec, "::"); ok {
		channels = []string{channel}
	}
	results, _, err := conda.SearchCondaPackages(ctx, p.Name, channels, false, 0)
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("conda lists no package %s in %s", p.Name, strings.Join(channels, ", "))
	}
	var out []string
	for _, v := range results[0].Versions {
		if p.Admits(v) {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("conda lists no version of %s within %s", p.Name, PackageRange(p))
	}
	return out, nil
}

// PinCommand is the command that pins the pin=true packages in a new overlay, run after its packages install, or "" when none is pinned.
func PinCommand(pkgs []helperscript.Package) string {
	var cmds []string
	for _, p := range pkgs {
		if p.Pin {
			cmds = append(cmds, "mm pin add "+p.Name)
		}
	}
	return strings.Join(cmds, " && ")
}

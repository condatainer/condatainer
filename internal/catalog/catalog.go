// Package catalog reads recipe collections: what a source offers, what a recipe
// declares, and in what order a dependency graph has to be built.
//
// Every decision that follows is the caller's, so nothing here reads process
// state, prints, or knows what an overlay is.
package catalog

import (
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
)

// DeriveType reports the type of a recipe from its module name and file format.
//   - A source's layout puts both in the recipe's path: recipes/<name> for a script, recipes/<name>.def for a definition. A template's name is its #TARGET:.
//   - A .def is always os. A script takes #TYPE: when it declares app or data, else data at three or more name parts, else app.
func DeriveType(name, target string, isDef bool, declared string) artifact.Type {
	if isDef {
		return artifact.TypeOS
	}
	switch artifact.Type(declared) {
	case artifact.TypeApp, artifact.TypeData:
		return artifact.Type(declared)
	}
	path := target
	if path == "" {
		path = name
	}
	if strings.Count(path, "/") >= 2 {
		return artifact.TypeData
	}
	return artifact.TypeApp
}

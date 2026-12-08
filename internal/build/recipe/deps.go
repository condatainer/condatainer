package recipe

import (
	"errors"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
)

// CheckDeps reports why a build of this type may not declare these dependencies, or nil.
//   - Only data may declare #DEP:. An app is prebuilt and self-contained, and an os is self-contained by definition. A recipe that needs a compiler is an os artifact providing one.
//   - A build dependency is a name/version, never a path. A built artifact records each edge as a name plus a complete identity, and a path supplies neither.
//   - Reading a recipe does not apply it, since the type depends on the recipe's source path.
func CheckDeps(name string, typ artifact.Type, deps []string) error {
	if len(deps) == 0 {
		return nil
	}
	var errs []error

	if typ != artifact.TypeData {
		errs = append(errs, utils.Refuse(ErrInvalid, "%s is type %s and may not declare #DEP: (%s); only data has build dependencies",
			name, typ, strings.Join(deps, ", ")))
	}

	var paths []string
	for _, dep := range deps {
		if module.IsPathDep(dep) {
			paths = append(paths, dep)
		}
	}
	if len(paths) > 0 {
		errs = append(errs, utils.Refuse(ErrInvalid, "%s declares #DEP: %s; a build dependency must be a name/version, not an overlay path",
			name, strings.Join(paths, ", ")))
	}

	return errors.Join(errs...)
}

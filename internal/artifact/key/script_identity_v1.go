package key

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
)

// deriveScriptIdentityV1 answers: "Which exact script build is this?"
//
// Preimage, in canonical order:
//   - artifact type
//   - architecture, or noarch
//   - every #ENV value
//   - comment-stripped recipe digest
//   - every #INPUT: input's name and the digest of the bytes fetched
//   - every selected placeholder, and every #VAR: value the digest of the recipe still names
//   - every direct dependency's name and exact identity
//
// An unkeyed or half-keyed dependency contributes its name plus "unrecorded". The artifact name and dependency equivalence keys never enter this scheme.
func deriveScriptIdentityV1(a Artifact) (Value, Model, error) {
	if a.Type != artifact.TypeApp && a.Type != artifact.TypeData {
		return Value{}, Model{}, fmt.Errorf("%s cannot derive type %s", ScriptIdentityV1, a.Type)
	}
	if a.Type != artifact.TypeData && len(a.Deps) > 0 {
		return Value{}, Model{}, fmt.Errorf("%s %s cannot have dependencies", ScriptIdentityV1, a.Type)
	}

	if a.Arch == "" {
		return Value{}, Model{}, fmt.Errorf("%s needs the architecture", ScriptIdentityV1)
	}

	model := Model{
		Kind:         KindIdentity,
		Type:         a.Type,
		Arch:         a.Arch,
		Env:          Env(a.Env),
		Recipe:       RecipeDigest(a.Recipe),
		Inputs:       inputValues(a.Inputs),
		Placeholders: Placeholders(bodyValues(a)),
		Deps:         scriptIdentityDependenciesV1(a.Deps),
	}
	derived, err := valueFromModel(ScriptIdentityV1, model)
	return derived, model, err
}

func scriptIdentityDependenciesV1(deps []Dep) []DependencyValue {
	if len(deps) == 0 {
		return nil
	}
	out := make([]DependencyValue, 0, len(deps))
	for _, dep := range deps {
		fields := []string{dep.Name, meta.Unrecorded}
		if dep.Recorded() {
			fields = []string{dep.Name, dep.Identity.Scheme, dep.Identity.Digest()}
		}
		out = append(out, DependencyValue{Type: dep.Type, Fields: fields})
	}
	return out
}

package key

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/artifact"
)

// deriveDefinitionIdentityV1 answers: "Which exact definition build is this?"
//
// Preimage, in canonical order:
//   - artifact type
//   - architecture
//   - every #ENV value
//   - comment-stripped definition digest
//   - resolved upstream image digest of each stage that has one, in stage order
//   - every #INPUT: input's name and the digest of the bytes fetched
//   - every selected placeholder, and every #VAR: value the digest of the recipe still names
//
// Definitions cannot have dependencies. The written upstream references already reach the key through the recipe, and From pins the bytes they resolved to. A failed resolution contributes the explicit "unrecorded" marker.
func deriveDefinitionIdentityV1(a Artifact) (Value, Model, error) {
	if a.Type != artifact.TypeOS {
		return Value{}, Model{}, fmt.Errorf("%s cannot derive type %s", DefinitionIdentityV1, a.Type)
	}
	if len(a.Deps) > 0 {
		return Value{}, Model{}, fmt.Errorf("%s cannot have dependencies", DefinitionIdentityV1)
	}

	if a.Arch == "" {
		return Value{}, Model{}, fmt.Errorf("%s needs the architecture", DefinitionIdentityV1)
	}

	model := Model{
		Kind:         KindIdentity,
		Type:         a.Type,
		Arch:         a.Arch,
		Env:          Env(a.Env),
		Recipe:       RecipeDigest(a.Recipe),
		From:         a.From,
		Inputs:       inputValues(a.Inputs),
		Placeholders: Placeholders(bodyValues(a)),
	}
	derived, err := valueFromModel(DefinitionIdentityV1, model)
	return derived, model, err
}

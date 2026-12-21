package key

import (
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
)

// inputFile builds a fetched-input record whose digest is the hash of text, so a
// test can say "different bytes" without writing hex.
func inputFile(name, text string) meta.InputFile {
	return meta.InputFile{Name: name, SHA256: Sum([]byte(text))}
}

func TestSourcesEnterIdentitySortedByName(t *testing.T) {
	gtf, genome := inputFile("gtf", "annotation"), inputFile("genome", "assembly")
	a := Artifact{
		Arch:   "amd64",
		Type:   artifact.TypeData,
		Recipe: []byte("echo build\n"),
		Inputs: []meta.InputFile{gtf, genome},
	}

	_, model, err := deriveScriptIdentityV1(a)
	if err != nil {
		t.Fatal(err)
	}
	preimage, err := Marshal(model)
	if err != nil {
		t.Fatal(err)
	}

	want := strings.Join([]string{
		"type=data",
		"arch=amd64",
		"recipe=" + RecipeDigest(a.Recipe),
		"input=genome=" + genome.Digest(),
		"input=gtf=" + gtf.Digest(),
		"",
	}, "\n")
	if got := string(preimage); got != want {
		t.Errorf("preimage =\n%s\nwant\n%s", got, want)
	}

	// Declaration order must not move the key.
	a.Inputs = []meta.InputFile{genome, gtf}
	reordered, _, err := deriveScriptIdentityV1(a)
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := deriveScriptIdentityV1(Artifact{
		Arch: "amd64",
		Type: artifact.TypeData, Recipe: a.Recipe,
		Inputs: []meta.InputFile{gtf, genome},
	})
	if reordered.Ref.SHA256 != first.Ref.SHA256 {
		t.Error("declaration order changed the identity")
	}
}

// A re-cut upstream file is the case this whole scheme exists for: same recipe,
// same placeholders, different bytes.
func TestRecutInputMovesIdentityButNotEquivalence(t *testing.T) {
	type scheme func(Artifact) (Value, Model, error)
	for _, tc := range []struct {
		name            string
		typ             artifact.Type
		recipe          string
		identity, equiv scheme
	}{
		{"script", artifact.TypeData, "echo build\n", deriveScriptIdentityV1, deriveScriptEquivV1},
		// The #INPUT: line is a comment, which the recipe digest drops, so only the input line sees the bytes.
		{"definition", artifact.TypeOS, "#INPUT: deb\nBootstrap: docker\nFrom: ubuntu:24.04\n", deriveDefinitionIdentityV1, deriveDefinitionEquivV1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := Artifact{
				Arch:   "amd64",
				Type:   tc.typ,
				Recipe: []byte(tc.recipe),
				Inputs: []meta.InputFile{inputFile("gtf", "release 49")},
			}
			recut := base
			recut.Inputs = []meta.InputFile{inputFile("gtf", "release 49, corrected")}

			derive := func(s scheme, a Artifact) string {
				value, _, err := s(a)
				if err != nil {
					t.Fatal(err)
				}
				return value.Ref.SHA256
			}
			if derive(tc.identity, base) == derive(tc.identity, recut) {
				t.Error("a re-cut input left the identity unchanged")
			}
			if derive(tc.equiv, base) != derive(tc.equiv, recut) {
				t.Error("a re-cut input moved equivalence; an installed build would stop substituting")
			}
		})
	}
}

func TestInputModelRejectsBadInput(t *testing.T) {
	good := InputValue{Name: "gtf", Digest: Digest([]byte("x"))}
	for _, tc := range []struct {
		name  string
		model Model
		want  string
	}{
		{
			name:  "equivalence carries no inputs",
			model: Model{Kind: KindEquiv, Type: artifact.TypeData, Inputs: []InputValue{good}},
			want:  "identity only",
		},
		{
			name: "digest must be sha256",
			model: Model{Kind: KindIdentity, Type: artifact.TypeData,
				Inputs: []InputValue{{Name: "gtf", Digest: "deadbeef"}}},
			want: "not a sha256 digest",
		},
		{
			name: "name must be a token",
			model: Model{Kind: KindIdentity, Type: artifact.TypeData,
				Inputs: []InputValue{{Name: "two words", Digest: good.Digest}}},
			want: "not a usable input name",
		},
		{
			name: "one name once",
			model: Model{Kind: KindIdentity, Type: artifact.TypeData,
				Inputs: []InputValue{good, good}},
			want: "appears more than once",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Marshal(tc.model)
			if err == nil {
				t.Fatal("expected a rejection")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

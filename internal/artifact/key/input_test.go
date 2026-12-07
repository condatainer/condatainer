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
	base := Artifact{
		Type:   artifact.TypeData,
		Recipe: []byte("echo build\n"),
		Inputs: []meta.InputFile{inputFile("gtf", "release 49")},
	}
	recut := base
	recut.Inputs = []meta.InputFile{inputFile("gtf", "release 49, corrected")}

	beforeID, _, err := deriveScriptIdentityV1(base)
	if err != nil {
		t.Fatal(err)
	}
	afterID, _, err := deriveScriptIdentityV1(recut)
	if err != nil {
		t.Fatal(err)
	}
	if beforeID.Ref.SHA256 == afterID.Ref.SHA256 {
		t.Error("a re-cut input left the identity unchanged")
	}

	beforeEq, _, err := deriveScriptEquivV1(base)
	if err != nil {
		t.Fatal(err)
	}
	afterEq, _, err := deriveScriptEquivV1(recut)
	if err != nil {
		t.Fatal(err)
	}
	if beforeEq.Ref.SHA256 != afterEq.Ref.SHA256 {
		t.Error("a re-cut input moved equivalence; an installed index would stop substituting")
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

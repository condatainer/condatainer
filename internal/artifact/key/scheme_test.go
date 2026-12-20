package key

import (
	"fmt"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/lifecycle"
)

// Verification hashes the recipe and never reads its headers, so a recipe the reader refuses still verifies.
func TestVerifyDoesNotReadRecipeHeaders(t *testing.T) {
	recipe := []byte("#MIN_VERSION: not-a-version\n#NOPE: x\necho\n")
	m := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          "tool/1.0",
		Type:          artifact.TypeApp,
		BuildType:     "script",
		Platform:      meta.NativePlatform(),
		Source:        meta.Source{Files: []string{meta.RecipeFileName}},
	}
	sources := Sources{meta.RecipeFileName: recipe}
	derived, err := Generate(m, sources)
	if err != nil {
		t.Fatal(err)
	}
	m.Keys = derived.Keys()
	if _, err := Verify(m, sources); err != nil {
		t.Errorf("Verify = %v", err)
	}
}

func TestScriptSchemesHaveCanonicalPreimages(t *testing.T) {
	recipe := []byte("#TARGET:data/{{v}}\n#PH: v values=1,2\n#ENV: B value={prefix}/b\n#ENV: A value={{v}}\necho {{v}}\n")
	starID, starEq := idKey("star-id"), eqKey("star-eq")
	samID, samEq := idKey("sam-id"), eqKey("sam-eq")
	genomeID, genomeEq := idKey("genome-id"), eqKey("genome-eq")
	m := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          "data/1/star/1",
		Type:          artifact.TypeData,
		BuildType:     "script",
		Platform:      meta.NativePlatform(),
		Source: meta.Source{
			Files:        []string{meta.RecipeFileName},
			Placeholders: map[string]string{"v": "1"},
			Env:          []meta.EnvVar{{Key: "B", Value: "{prefix}/b"}, {Key: "A", Value: "1"}},
		},
		Dependencies: []meta.Dependency{
			{Name: "star/1", Type: artifact.TypeApp, Identity: starID, Equiv: starEq, Role: meta.RoleApp},
			{Name: "samtools/1", Type: artifact.TypeApp, Identity: samID, Equiv: samEq, Role: meta.RoleHistory},
			{Name: "genome/1", Type: artifact.TypeData, Identity: genomeID, Equiv: genomeEq, Role: meta.RoleData},
		},
	}

	got, err := Generate(m, Sources{meta.RecipeFileName: recipe})
	if err != nil {
		t.Fatal(err)
	}
	wantIdentity := strings.Join([]string{
		"type=data",
		"arch=" + meta.NativeArch(),
		"env=A=1",
		"env=B={prefix}/b",
		"recipe=" + RecipeDigest(recipe),
		"ph=v=1",
		"dep=app samtools/1 " + keyText(samID),
		"dep=app star/1 " + keyText(starID),
		"dep=data genome/1 " + keyText(genomeID),
		"",
	}, "\n")
	wantEquiv := strings.Join([]string{
		"type=data",
		"env=A=1",
		"env=B={prefix}/b",
		"recipe=" + RecipeDigest(recipe),
		"ph=v=1",
		"dep=app star/1",
		"dep=data " + keyText(genomeEq),
		"",
	}, "\n")
	if string(got.Identity.Preimage) != wantIdentity {
		t.Errorf("identity preimage:\n%s\nwant:\n%s", got.Identity.Preimage, wantIdentity)
	}
	if string(got.Equiv.Preimage) != wantEquiv {
		t.Errorf("equivalence preimage:\n%s\nwant:\n%s", got.Equiv.Preimage, wantEquiv)
	}
	if got.Identity.Ref.Scheme != string(ScriptIdentityV1) ||
		got.Equiv.Ref.Scheme != string(ScriptEquivV1) {
		t.Errorf("schemes = %s / %s", got.Identity.Ref.Scheme, got.Equiv.Ref.Scheme)
	}
}

func TestDefinitionSchemesHaveCanonicalPreimages(t *testing.T) {
	recipe := []byte("Bootstrap: docker\nFrom: ubuntu:24.04\n")
	upstream := "sha256:" + strings.Repeat("a", 64)
	m := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          "ubuntu24/base",
		Type:          artifact.TypeOS,
		BuildType:     "def",
		Platform:      meta.NativePlatform(),
		Source:        meta.Source{Files: []string{meta.RecipeFileName}},
		Build: meta.Build{From: []meta.From{{
			Bootstrap: "docker", Ref: "ubuntu:24.04", Digest: upstream,
		}}},
	}
	got, err := Generate(m, Sources{meta.RecipeFileName: recipe})
	if err != nil {
		t.Fatal(err)
	}
	wantIdentity := fmt.Sprintf("type=os\narch=%s\nrecipe=%s\nfrom=%s\n",
		meta.NativeArch(), RecipeDigest(recipe), upstream)
	wantEquiv := fmt.Sprintf("type=os\nrecipe=%s\n", RecipeDigest(recipe))
	if string(got.Identity.Preimage) != wantIdentity || string(got.Equiv.Preimage) != wantEquiv {
		t.Errorf("preimages:\n%s\n%s", got.Identity.Preimage, got.Equiv.Preimage)
	}
	if got.Identity.Ref.Scheme != string(DefinitionIdentityV1) ||
		got.Equiv.Ref.Scheme != string(DefinitionEquivV1) {
		t.Errorf("schemes = %s / %s", got.Identity.Ref.Scheme, got.Equiv.Ref.Scheme)
	}
}

func TestCondaSchemesHashStoredExportsDirectly(t *testing.T) {
	explicit := []byte("@EXPLICIT\nhttps://example.test/pkg-1.0-h0.conda\n")
	environment := []byte("channels:\n  - conda-forge\ndependencies:\n  - pkg=1.0\n")
	m := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          "pkg/1.0",
		Type:          artifact.TypeApp,
		BuildType:     "conda",
		Platform:      meta.NativePlatform(),
		Source: meta.Source{Files: []string{
			conda.ExplicitFileName, conda.EnvironmentFileName,
		}},
	}
	got, err := Generate(m, Sources{
		conda.ExplicitFileName: explicit, conda.EnvironmentFileName: environment,
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Identity.Preimage) != string(explicit) || got.Identity.Ref.SHA256 != Sum(explicit) {
		t.Error("conda identity did not hash explicit.txt directly")
	}
	if string(got.Equiv.Preimage) != string(environment) || got.Equiv.Ref.SHA256 != Sum(environment) {
		t.Error("conda equivalence did not hash environment.yml directly")
	}
	if got.Identity.Ref.Scheme != string(CondaExplicitV1) ||
		got.Equiv.Ref.Scheme != string(CondaEnvironmentV1) {
		t.Errorf("schemes = %s / %s", got.Identity.Ref.Scheme, got.Equiv.Ref.Scheme)
	}
}

func TestVerifyRejectsOldAndUnknownSchemes(t *testing.T) {
	recipe := []byte("echo build\n")
	base := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          "tool/1",
		Type:          artifact.TypeApp,
		BuildType:     "script",
		Platform:      meta.NativePlatform(),
		Source:        meta.Source{Files: []string{meta.RecipeFileName}},
	}
	sources := Sources{meta.RecipeFileName: recipe}

	old := base
	old.Keys = meta.Keys{
		Identity: meta.KeyRef{SHA256: strings.Repeat("a", 64)},
		Equiv:    meta.KeyRef{SHA256: strings.Repeat("b", 64)},
	}
	if _, err := Verify(old, sources); err == nil {
		t.Error("old file-backed manifest was accepted")
	}

	generated, err := Generate(base, sources)
	if err != nil {
		t.Fatal(err)
	}
	unknownIdentity := base
	unknownIdentity.Keys = generated.Keys()
	unknownIdentity.Keys.Identity.Scheme = "script-identity-v2"
	if _, err := Verify(unknownIdentity, sources); err == nil || err.Error() != "unknown key scheme script-identity-v2" {
		t.Errorf("unknown identity scheme: %v", err)
	}

	unknownEquiv := base
	unknownEquiv.Keys = generated.Keys()
	unknownEquiv.Keys.Equiv.Scheme = "script-equiv-v2"
	unknownEquiv.Build.Tools = meta.BuildTools{Condatainer: meta.Tool{Version: "9.0.0"}, Apptainer: meta.Tool{Name: "apptainer", Version: "1.4.0"}}
	release := lifecycle.Client
	lifecycle.Client = "1.0.0"
	t.Cleanup(func() { lifecycle.Client = release })
	want := "unknown key scheme script-equiv-v2 (built by CondaTainer 9.0.0; this is 1.0.0)"
	if _, err := Verify(unknownEquiv, sources); err == nil || err.Error() != want {
		t.Errorf("unknown equivalence scheme: %v", err)
	}

	mismatchedPair := base
	mismatchedPair.Keys = generated.Keys()
	mismatchedPair.Keys.Equiv.Scheme = string(DefinitionEquivV1)
	if _, err := Verify(mismatchedPair, sources); err == nil {
		t.Error("mismatched known scheme pair was accepted")
	}
}

// A #VAR: value enters both keys when the recipe digest still names it. One written only in a header counts through what that header records.
func TestAVarEntersTheKeysWhereTheBodyReadsIt(t *testing.T) {
	keys := func(recipe, java string) meta.Keys {
		t.Helper()
		m := meta.Manifest{
			SchemaVersion: meta.SchemaVersion,
			Name:          "tool/1.0",
			Type:          artifact.TypeApp,
			BuildType:     "script",
			Platform:      meta.NativePlatform(),
			Source:        meta.Source{Files: []string{meta.RecipeFileName}, Placeholders: map[string]string{"v": "1.0"}},
		}
		if java != "" {
			m.Source.Vars = map[string]string{"java": java}
		}
		derived, err := Generate(m, Sources{meta.RecipeFileName: []byte(recipe)})
		if err != nil {
			t.Fatal(err)
		}
		return derived.Keys()
	}

	body := "#VAR: java value=17\necho {{v}} {{java}}\n"
	if a, b := keys(body, "17"), keys(body, "21"); a.Identity == b.Identity || a.Equiv == b.Equiv {
		t.Error("a var the body reads did not move both keys")
	}

	header := "#INPUT: jdk arch=noarch url=https://example.org/{{java}}\n# {{java}}\necho {{v}}\n"
	if a, b := keys(header, "17"), keys(header, "21"); a != b {
		t.Error("a var only a header reads moved a key")
	}
	if a, b := keys(header, "17"), keys(header, ""); a != b {
		t.Error("a var only a header reads changed the keys of a recipe without it")
	}
}

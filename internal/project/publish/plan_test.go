package publish

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/registry"
)

// buildPlan vendors the artifacts, pins the named ones, and plans a push.
func buildPlan(t *testing.T, root string, l *lock.Lock, opts Options) *Plan {
	t.Helper()
	verified, problems := lock.Verify(root, l)
	if len(problems) > 0 {
		t.Fatalf("fixture does not verify: %v", problems)
	}
	plan, err := Build(root, l, verified, opts)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return plan
}

func lockWith(t *testing.T, root string, push string) *lock.Lock {
	t.Helper()
	l := lock.New()
	l.OCI = lock.OCI{Push: push}
	return l
}

func TestBuildPublishesThePinsAlone(t *testing.T) {
	root := projectRoot(t)
	_, depManifest := vendorData(t, root, "cutadapt/5.0", "echo cutadapt\n")
	pin, _ := vendorData(t, root, "grch38/genome/gencode49", "echo index\n", meta.Dependency{
		Name:     depManifest.Name,
		Type:     depManifest.Type,
		Identity: depManifest.Keys.Identity,
		Equiv:    depManifest.Keys.Equiv,
		Role:     "data",
	})

	l := lockWith(t, root, "ghcr.io/lab/p/cnt")
	l.Pins["grch38/genome/gencode49"] = pinOf(pin)

	plan := buildPlan(t, root, l, Options{})
	if len(plan.Steps) != 1 || plan.Steps[0].Artifact != pin {
		t.Fatalf("the plan is not the pins alone: %#v", plan.Steps)
	}
	// A pin takes the build tag, then the name tag, each ending in the architecture.
	tags := plan.Steps[0].Tags
	if len(tags) != 2 || registry.IsNameTag(tags[0]) || !registry.IsNameTag(tags[1]) ||
		!strings.HasSuffix(tags[0], "__"+meta.NativeArch()) || !strings.HasSuffix(tags[1], "__"+meta.NativeArch()) {
		t.Errorf("a pin's tags = %v, want its build tag and its name tag for %s", tags, meta.NativeArch())
	}
}

// A push with no destination cannot be planned, and the message has to name the
// command that fixes it.
func TestBuildRefusesWithoutADestination(t *testing.T) {
	root := projectRoot(t)
	l := lock.New()
	verified, _ := lock.Verify(root, l)
	_, err := Build(root, l, verified, Options{})
	if err == nil || !strings.Contains(err.Error(), "project registry set") {
		t.Errorf("err = %v, want one naming `project registry set`", err)
	}
}

// A public endpoint refuses an undeclared app, and the refusal has to reach the
// plan's problems rather than being silently dropped from the set.
func TestBuildRefusesWhatTheEndpointWillNotTake(t *testing.T) {
	root := projectRoot(t)
	app := vendorApp(t, root, "star/2.7.11b", "echo star\n")

	l := lockWith(t, root, "ghcr.io/lab/p/cnt")
	l.Pins["star/2.7.11b"] = pinOf(app)

	plan := buildPlan(t, root, l, Options{})
	if len(plan.Steps) != 1 || plan.Steps[0].Disposition != Refused {
		t.Fatalf("an undeclared app was not refused: %#v", plan.Steps)
	}
	if plan.Complete() {
		t.Error("a refusal did not reach the plan's problems")
	}

	// Declared, and it publishes. The type rule is a default for an unanswered
	// question, not an absolute.
	l.OCI.Audience = "restricted"
	if plan := buildPlan(t, root, l, Options{}); plan.Steps[0].Disposition != Upload {
		t.Errorf("a restricted endpoint refused an app: %#v", plan.Steps[0])
	}
}

// A copy the source's registry serves is never uploaded, so the endpoint's rule does not stop the push.
func TestRefineSettlesARefusalTheSourceServes(t *testing.T) {
	root := projectRoot(t)
	served := vendorApp(t, root, "star/2.7.11b", "echo star\n")
	l := lockWith(t, root, "127.0.0.1:1/p/cnt")
	l.Pins["star/2.7.11b"] = pinOf(served)
	cat := collection(t, serveManifest(t, nil))

	plan := buildPlan(t, root, l, Options{})
	Refine(context.Background(), root, plan, cat, Options{})
	if step := plan.Steps[0]; step.Disposition != Served || step.Reason != "" {
		t.Errorf("a refused overlay its source serves = %+v, want served", step)
	}
	if !plan.Complete() {
		t.Errorf("a settled refusal left problems: %v", plan.Problems)
	}

	plan = buildPlan(t, root, l, Options{All: true})
	Refine(context.Background(), root, plan, cat, Options{All: true})
	if plan.Steps[0].Disposition != Refused || plan.Complete() {
		t.Errorf("--all did not keep the refusal: %+v", plan.Steps[0])
	}

	plan = buildPlan(t, root, l, Options{})
	Refine(context.Background(), root, plan, collection(t, "127.0.0.1:1"), Options{})
	if plan.Steps[0].Disposition != Refused || plan.Complete() {
		t.Errorf("a source that does not answer settled the refusal: %+v", plan.Steps[0])
	}
}

// Only a public project whose overlay is nowhere but in a restricted registry is marked.
func TestRefineMarksACopyOthersMayNotGet(t *testing.T) {
	root := projectRoot(t)
	app := vendorApp(t, root, "star/2.7.11b", "echo star\n")
	const destination = "127.0.0.1:1/p/cnt"
	own := lock.Remote{Repository: destination, ManifestDigest: "sha256:" + strings.Repeat("a", 64)}
	address := serveManifest(t, nil)

	for _, tc := range []struct {
		name            string
		source, project registry.Audience
		recorded        []lock.Remote
		want            bool
	}{
		{"restricted source, public project", registry.Restricted, registry.Public, nil, true},
		{"restricted source, restricted project", registry.Restricted, registry.Restricted, nil, false},
		{"public source, public project", registry.Public, registry.Public, nil, false},
		{"a copy in the project's own registry", registry.Restricted, registry.Public, []lock.Remote{own}, false},
	} {
		l := lockWith(t, root, destination)
		l.OCI.Audience = string(tc.project)
		l.Pins["star/2.7.11b"] = pinOf(app)
		plan := buildPlan(t, root, l, Options{})
		plan.Steps[0].Recorded = tc.recorded
		cat := collection(t, address)
		cat[0].Desc.OCI.Audience = string(tc.source)

		Refine(context.Background(), root, plan, cat, Options{})
		if step := plan.Steps[0]; step.Disposition != Served || step.Restricted != tc.want {
			t.Errorf("%s: disposition %s, restricted %v, want %v", tc.name, step.Disposition, step.Restricted, tc.want)
		}
	}
}

// Two pins sharing a manifest name: neither can hold the name tag, since
// it is a claim about which one the project uses.
func TestAmbiguousNamesLoseTheNameTag(t *testing.T) {
	root := projectRoot(t)
	one, _ := vendorData(t, root, "grch38/genome/gencode49", "echo one\n")
	two, _ := vendorData(t, root, "grch38/genome/gencode49", "echo two\n")
	if one == two {
		t.Fatal("the fixture produced one artifact, not two identities of one name")
	}

	l := lockWith(t, root, "ghcr.io/lab/p/cnt")
	l.Pins["grch38/genome/gencode49"] = pinOf(one)
	l.Pins["path:overlays/gencode49.sqf"] = pinOf(two)

	// Build resolves it, not Refine: the collision check runs right after, and
	// a shared plain tag left in place would refuse the whole push offline.
	plan := buildPlan(t, root, l, Options{})
	if !plan.Complete() {
		t.Fatalf("a shared name refused the push: %v", plan.Problems)
	}
	if len(plan.Ambiguous) != 1 || plan.Ambiguous[0] != "grch38/genome/gencode49" {
		t.Errorf("ambiguous = %v, want the shared name once", plan.Ambiguous)
	}
	for _, step := range plan.Steps {
		for _, tag := range step.Tags {
			if registry.IsNameTag(tag) {
				t.Errorf("%s kept the ambiguous name tag %q", step.Name, tag)
			}
		}
		if len(step.Tags) != 1 {
			t.Errorf("%s should keep exactly its qualified tag, got %v", step.Name, step.Tags)
		}
	}
}

// A tag whose spelling depended on the rest of the set would be unfindable from
// the artifact alone, which is what lets a re-push skip an upload. So a
// collision refuses rather than lengthening the prefix.
func TestTagCollisionRefuses(t *testing.T) {
	plan := &Plan{Steps: []Step{
		{Artifact: "provenance/a", Tags: []string{"x--1.0__aaaaaaaaaaaa"}},
		{Artifact: "provenance/b", Tags: []string{"x--1.0__aaaaaaaaaaaa"}},
	}}
	if err := checkTagCollisions(plan); err == nil {
		t.Error("two artifacts composing one tag were not refused")
	}
}

// Every frozen environment is named meta.EnvName, so a project pinning two
// shares a name by construction. A frozen environment takes no name tag, so
// that plans as two build tags and no ambiguity, never as a collision that
// refuses the whole push.
func TestTwoFrozenEnvironmentsPublish(t *testing.T) {
	root := projectRoot(t)
	one := vendorEnv(t, root, strings.Repeat("1a", 32))
	two := vendorEnv(t, root, strings.Repeat("2b", 32))

	l := lockWith(t, root, "ghcr.io/lab/p/cnt")
	l.OCI.Audience = "restricted" // A snapshot never reaches a public endpoint.
	l.Pins["path:overlays/analysis.sqf"] = manualPinOf(one)
	l.Pins["path:overlays/dev.sqf"] = manualPinOf(two)

	plan := buildPlan(t, root, l, Options{})
	if !plan.Complete() {
		t.Fatalf("two environments refused the push: %v", plan.Problems)
	}
	if len(plan.Ambiguous) != 0 {
		t.Errorf("ambiguous = %v, want none: a frozen environment has no name tag", plan.Ambiguous)
	}
	for _, step := range plan.Steps {
		if step.Disposition != Upload {
			t.Errorf("%s: disposition %q, %s", step.Artifact, step.Disposition, step.Reason)
		}
		if len(step.Tags) != 1 || !strings.HasPrefix(step.Tags[0], meta.EnvName+"__") {
			t.Errorf("%s tags = %v, want one qualified tag", step.Artifact, step.Tags)
		}
	}
}

// A digest the lock already records is proof the destination holds the build,
// so the manifest is not read. An unrecorded one is read and checked.
func TestAlreadyPublishedReadsNoManifestForARecordedDigest(t *testing.T) {
	root := projectRoot(t)
	_, manifest := vendorData(t, root, "grch38/genome/gencode49", "echo index\n")
	annotations := map[string]string{
		registry.AnnTitle:          manifest.Name,
		registry.AnnSchema:         "1",
		registry.AnnArch:           "amd64",
		registry.AnnIdentityScheme: manifest.Keys.Identity.Scheme,
		registry.AnnIdentitySHA:    manifest.Keys.Identity.SHA256,
		registry.AnnEquivScheme:    manifest.Keys.Equiv.Scheme,
		registry.AnnEquivSHA:       manifest.Keys.Equiv.SHA256,
	}
	address, reads := serveCountedManifest(t, annotations)
	repository := address + "/cnt"
	base, repo, err := registry.SplitCoordinate(repository)
	if err != nil {
		t.Fatal(err)
	}
	head, err := registry.ResolveTag(context.Background(), base, repo, "star__amd64")
	if err != nil {
		t.Fatal(err)
	}

	plan := func(recorded []lock.Remote) *Plan {
		return &Plan{Repository: repository, Steps: []Step{{
			Name: manifest.Name, Identity: manifest.Keys.Identity.Digest(),
			Disposition: Upload, Tags: []string{"star__amd64"}, Recorded: recorded,
		}}}
	}

	known := plan([]lock.Remote{{Repository: repository, ManifestDigest: head.Digest.String()}})
	markAlreadyPublished(context.Background(), known)
	if known.Steps[0].Disposition != Present || known.Steps[0].Remote.ManifestDigest != head.Digest.String() {
		t.Errorf("a recorded digest = %+v, want present at that digest", known.Steps[0])
	}
	if reads.Load() != 0 {
		t.Errorf("a recorded digest read %d manifests, want none", reads.Load())
	}

	unknown := plan(nil)
	markAlreadyPublished(context.Background(), unknown)
	if unknown.Steps[0].Disposition != Present {
		t.Errorf("an unrecorded build = %+v, want present after its manifest is checked", unknown.Steps[0])
	}
	if reads.Load() != 1 {
		t.Errorf("an unrecorded build read %d manifests, want one", reads.Load())
	}
}

// A build already in the destination gets the name tag it lacks, and leaves one that names another build.
func TestPushAddsAMissingNameTag(t *testing.T) {
	const nameTag = "grch38--genome--gencode49__noarch"
	for _, tc := range []struct {
		name, holds string // holds is what the name tag names at first
		added       bool
	}{
		{"missing", "", true},
		{"another build", "sha256:" + strings.Repeat("b", 64), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := projectRoot(t)
			artifact, manifest := vendorData(t, root, "grch38/genome/gencode49", "echo index\n")
			body := []byte(`{"schemaVersion":2,"mediaType":"` + ocispec.MediaTypeImageManifest + `"}`)
			held := digest.FromBytes(body).String()
			tags := map[string]string{"build": held}
			if tc.holds != "" {
				tags[nameTag] = tc.holds
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ref := path.Base(r.URL.Path)
				if r.Method == http.MethodPut {
					tags[ref] = held
					w.Header().Set("Docker-Content-Digest", held)
					w.WriteHeader(http.StatusCreated)
					return
				}
				at := tags[ref]
				if ref == held {
					at = held
				}
				if at == "" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
				w.Header().Set("Docker-Content-Digest", at)
				w.Header().Set("Content-Length", itoa(len(body)))
				if r.Method != http.MethodHead {
					w.Write(body) //nolint:errcheck
				}
			}))
			defer server.Close()

			repository := strings.TrimPrefix(server.URL, "http://") + "/p/cnt"
			l := lockWith(t, root, repository)
			l.Pins["grch38/genome/gencode49"] = pinOf(artifact)
			if err := lock.Publish(root, l); err != nil {
				t.Fatal(err)
			}
			plan := &Plan{Repository: repository, Steps: []Step{{
				Artifact: artifact, Name: manifest.Name, Identity: manifest.Keys.Identity.Digest(), Disposition: Upload,
				Tags: []string{"build", nameTag}, Recorded: []lock.Remote{{Repository: repository, ManifestDigest: held}},
			}}}
			Refine(t.Context(), root, plan, nil, Options{})
			if step := plan.Steps[0]; step.Disposition != Present || (len(step.Tags) == 1) != tc.added {
				t.Fatalf("step = %+v", step)
			}
			if _, err := Run(t.Context(), root, plan, Options{}); err != nil {
				t.Fatal(err)
			}
			want := tc.holds
			if tc.added {
				want = held
			}
			if tags[nameTag] != want {
				t.Errorf("name tag holds %q, want %q", tags[nameTag], want)
			}
		})
	}
}

// Only this machine's artifact is published; another architecture's is
// another machine's to push.
func TestBuildPublishesOnlyThisMachinesArtifact(t *testing.T) {
	root := projectRoot(t)
	own, _ := vendorData(t, root, "grch38/genome/gencode49", "echo own\n")
	other := "arm64"
	if meta.NativeArch() == "arm64" {
		other = "amd64"
	}
	foreign, _ := vendorDataFor(t, root, "grch38/genome/gencode49", "echo foreign\n", other)

	l := lockWith(t, root, "ghcr.io/lab/p/cnt")
	l.Archs = []string{"amd64", "arm64"}
	l.Pins["grch38/genome/gencode49"] = lock.PinEntry{Artifacts: map[string]string{meta.NativeArch(): own, other: foreign}}

	plan := buildPlan(t, root, l, Options{})
	if len(plan.Steps) != 1 || plan.Steps[0].Artifact != own {
		t.Fatalf("steps = %#v, want only %s", plan.Steps, own)
	}
}

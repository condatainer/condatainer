package publish

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/registry"
)

// ErrIncomplete reports that a push did not publish everything it planned.
var ErrIncomplete = errors.New("push is incomplete")

// Failure is a step that was not published, and why.
type Failure struct {
	Step   Step
	Reason string
}

func (f Failure) String() string { return f.Step.Name + ": " + f.Reason }

// Report is what a push did.
type Report struct {
	Repository string
	Published  []Step
	Failures   []Failure
	// AmbiguousNames are pins that share a manifest name, so no plain name
	// tag could say which one the project uses.
	AmbiguousNames []string
}

// Refine asks the network what the checkout cannot: whether a collection already
// serves an artifact, and whether the destination already holds it.
//
//   - Both only remove work. Neither adds an artifact or changes what it publishes as.
//   - A copy a collection serves needs no upload, so it settles a refusal too, unless opts.All asks for the upload.
//   - An unreachable or unauthorized registry leaves the plan as computed, and the push proceeds.
//   - A redundant upload costs less than a push nobody can complete offline.
func Refine(ctx context.Context, root string, plan *Plan, cat catalog.Catalog, opts Options) {
	if !opts.All {
		markUpstreamServed(ctx, root, plan, cat)
	}
	markAlreadyPublished(ctx, plan)
}

// markUpstreamServed drops artifacts a collection already publishes at this
// exact identity, recording where instead of uploading a second copy.
//
// Evaluated now rather than trusted from the lock: a recorded location that no
// longer resolves does not count, so the default set republishes it rather than
// leaving the project pointing at something gone.
func markUpstreamServed(ctx context.Context, root string, plan *Plan, cat catalog.Catalog) {
	candidates := make([]string, 0, len(plan.Steps))
	for _, step := range plan.Steps {
		candidates = append(candidates, step.Artifact)
	}
	served := Upstream(ctx, root, candidates, cat)
	for i, step := range plan.Steps {
		remotes, ok := served[step.Artifact]
		if !ok || len(remotes) == 0 {
			continue
		}
		if step.Disposition == Refused {
			// One occurrence: another step of the same name may be refused for the same reason.
			if at := slices.Index(plan.Problems, step.refusal()); at >= 0 {
				plan.Problems = slices.Delete(plan.Problems, at, at+1)
			}
			plan.Steps[i].Reason = ""
		}
		plan.Steps[i].Disposition = Served
		plan.Steps[i].Remote = &remotes[0]
		plan.Steps[i].Tags = nil
		plan.Steps[i].Restricted = plan.Audience == string(registry.Public) &&
			restrictedRegistry(cat, remotes[0].Repository) && !recordedIn(step, plan.Repository)
	}
}

// restrictedRegistry reports whether a source declares repository as a restricted registry.
func restrictedRegistry(cat catalog.Catalog, repository string) bool {
	return slices.ContainsFunc(cat, func(s *catalog.Source) bool {
		return s.Desc.OCI.Audience == string(registry.Restricted) &&
			registry.TrimBaseScheme(s.Desc.OCI.Registry) == repository
	})
}

// recordedIn reports whether the lock records a copy of this step in repository.
func recordedIn(step Step, repository string) bool {
	want := registry.TrimBaseScheme(repository)
	return slices.ContainsFunc(step.Recorded, func(r lock.Remote) bool {
		return registry.TrimBaseScheme(r.Repository) == want
	})
}

// markAlreadyPublished skips an upload the destination already holds.
//
//   - The build tag is resolved, which no pull limit counts. A digest the lock already records for this destination is proof of identical content, so nothing is read.
//   - Otherwise the manifest is read and its identity checked: a lock that lost its remotes finds its artifacts again.
func markAlreadyPublished(ctx context.Context, plan *Plan) {
	log := logging.FromContext(ctx)
	base, repo, err := registry.SplitCoordinate(plan.Repository)
	if err != nil {
		return
	}
	for i, step := range plan.Steps {
		if step.Disposition != Upload || len(step.Tags) == 0 {
			continue
		}
		head, err := registry.ResolveTag(ctx, base, repo, step.Tags[0])
		if err != nil {
			log.Debug("destination does not hold this overlay yet", "name", step.Name, "err", err)
			continue
		}
		if recorded(step, plan.Repository, head.Digest.String()) {
			markPresent(ctx, &plan.Steps[i], plan.Repository, base, repo, head.Digest.String())
			continue
		}
		desc, annotations, err := registry.ResolveArtifact(ctx, base, repo, step.Tags[0])
		if err != nil {
			log.Debug("destination does not hold this overlay yet", "name", step.Name, "err", err)
			continue
		}
		if got := registry.Identity(annotations); got.Digest() != step.Identity {
			// A content-keyed tag holding different content is a corrupted
			// package, not something to overwrite.
			plan.Steps[i].Disposition = Refused
			plan.Steps[i].Reason = fmt.Sprintf("%s already publishes %s, which is not this overlay",
				step.Tags[0], describe(got))
			plan.Problems = append(plan.Problems, plan.Steps[i].refusal())
			continue
		}
		markPresent(ctx, &plan.Steps[i], plan.Repository, base, repo, desc.Digest.String())
	}
}

// markPresent settles a step the destination holds at digest, leaving it the tags the destination lacks.
//   - A tag that names another build stays there: a push that uploads nothing does not take the name over.
//   - A tag the registry does not answer for is not counted as missing.
func markPresent(ctx context.Context, step *Step, repository, base, repo, digest string) {
	var missing []string
	for _, tag := range step.Tags[1:] {
		if _, err := registry.ResolveTag(ctx, base, repo, tag); errors.Is(err, registry.ErrNotFound) {
			missing = append(missing, tag)
		}
	}
	step.Disposition, step.Tags = Present, missing
	step.Remote = &lock.Remote{
		Repository:     strings.TrimRight(registry.TrimBaseScheme(repository), "/"),
		ManifestDigest: digest,
	}
}

// recorded reports whether the lock already records digest for this step in repository.
func recorded(step Step, repository, digest string) bool {
	want := registry.TrimBaseScheme(repository)
	return slices.ContainsFunc(step.Recorded, func(r lock.Remote) bool {
		return registry.TrimBaseScheme(r.Repository) == want && r.ManifestDigest == digest
	})
}

// Run publishes the plan and records where each artifact landed.
//   - It takes one lock transaction per artifact, not one at the end: a push is long over a link that can drop, and losing the record of completed uploads is worse than several small rewrites.
//   - Each transaction is atomic, and a recorded location stays true.
func Run(ctx context.Context, root string, plan *Plan, opts Options) (*Report, error) {
	log := logging.FromContext(ctx)
	report := &Report{Repository: plan.Repository, AmbiguousNames: plan.Ambiguous}
	base, repo, err := registry.SplitCoordinate(plan.Repository)
	if err != nil {
		return report, err
	}
	audience := registry.Audience(plan.Audience)

	for _, step := range plan.Steps {
		switch step.Disposition {
		case Refused:
			report.Failures = append(report.Failures, Failure{step, step.Reason})
			continue
		case Served, Present:
			if err := record(ctx, root, step); err != nil {
				report.Failures = append(report.Failures, Failure{step, err.Error()})
				continue
			}
			if step.Disposition == Present && len(step.Tags) > 0 {
				if err := registry.AddTags(ctx, base, repo, step.Remote.ManifestDigest, step.Tags); err != nil {
					if ctx.Err() != nil {
						return report, ctx.Err()
					}
					report.Failures = append(report.Failures, Failure{step, err.Error()})
					continue
				}
			}
			report.Published = append(report.Published, step)
			continue
		}

		path, err := locate(root, step)
		if err != nil {
			report.Failures = append(report.Failures, Failure{step, err.Error()})
			continue
		}
		label := step.Name
		if step.Destination != "" {
			label = lock.PathPrefix + step.Destination
		}
		log.Info("Publishing " + label)
		desc, err := registry.Publish(ctx, registry.PublishRequest{
			Path:       path,
			Repository: plan.Repository,
			Audience:   audience,
			Tags:       registry.TagRequest{Name: slices.ContainsFunc(step.Tags, registry.IsNameTag)},
			Source:     plan.Source,
		})
		if err != nil {
			// An interrupt is not a failure of this overlay, and the upload has told how far it got.
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			report.Failures = append(report.Failures, Failure{step, err.Error()})
			continue
		}
		step.Path = path
		step.Remote = &lock.Remote{
			Repository:     strings.TrimRight(registry.TrimBaseScheme(plan.Repository), "/"),
			ManifestDigest: desc.Digest.String(),
		}
		if err := record(ctx, root, step); err != nil {
			report.Failures = append(report.Failures, Failure{step, err.Error()})
			continue
		}
		report.Published = append(report.Published, step)
	}

	if len(report.Failures) > 0 {
		return report, ErrIncomplete
	}
	return report, nil
}

// record adds one artifact's location to the lock as it stands on disk.
func record(ctx context.Context, root string, step Step) error {
	if step.Remote == nil {
		return nil
	}
	current, held, err := lock.LoadForWrite(ctx, root)
	if err != nil {
		return err
	}
	defer held.Close() //nolint:errcheck
	if err := current.AddRemote(step.Artifact, *step.Remote); err != nil {
		return err
	}
	return lock.Publish(root, current)
}

// locate finds the artifact to upload on this machine, at the exact identity the
// lock pins.
//
// Identity and nothing looser: an equivalent artifact is a legitimate answer for
// what this machine runs and a lie about what the lock names, so publishing one
// would put a substitution behind an address the lock claims is exact.
func locate(root string, step Step) (string, error) {
	entry, err := lock.ReadEntry(root, step.Artifact)
	if err != nil {
		return "", err
	}
	// A project path is where the project *keeps* this artifact, so it is the
	// only place to read it from. A copy of the same identity in an images root
	// is a different file the project does not mount.
	if step.Destination != "" {
		at := filepath.Join(root, filepath.FromSlash(step.Destination))
		candidate, ok := project.LookupAt(at, entry.Manifest.Name, entry.Manifest.Keys, project.MatchIdentity)
		if !ok {
			return "", fmt.Errorf("%s is not at %s at %s; run `condatainer project set-match identity`, then `project restore`%s",
				entry.Manifest.Name, step.Destination, entry.Identity.Digest(), project.UnusableNote(entry.Manifest.Name, at, nil))
		}
		return candidate.Path, nil
	}
	candidate, ok := project.LookupLocal(entry.Manifest.Name, entry.Manifest.Keys, project.MatchIdentity, project.SearchDirs(root))
	if !ok {
		return "", fmt.Errorf("%s is not installed at %s; run `condatainer project set-match identity`, then `project restore`%s",
			entry.Manifest.Name, entry.Identity.Digest(), project.UnusableNote(entry.Manifest.Name, "", project.SearchDirs(root)))
	}
	return candidate.Path, nil
}

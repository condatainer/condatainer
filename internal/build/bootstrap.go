package build

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/registry"
)

// bootstrap is one stage's Bootstrap: and From: directives. Agent is what
// Apptainer's docs call the bootstrap agent, such as docker, oras or localimage.
type bootstrap struct {
	Agent string
	From  string
}

// ErrUnsupportedBootstrap reports a definition stage that bootstraps from library or shub.
var ErrUnsupportedBootstrap = errors.New("unsupported bootstrap agent")

// checkBootstrapAgents refuses a definition with a library or shub stage.
func checkBootstrapAgents(def []byte) error {
	for _, stage := range splitStages(def) {
		if agent := parseBootstrap(stage).Agent; slices.Contains([]string{"library", "shub"}, agent) {
			return fmt.Errorf("%w %q", ErrUnsupportedBootstrap, agent)
		}
	}
	return nil
}

// stageStart is where Apptainer begins a stage: any line starting with Bootstrap:, in any case, inside a section too.
var stageStart = regexp.MustCompile(`(?mi)^bootstrap:`)

// splitStages cuts def where each stage begins.
//   - The parts join back to def.
//   - Text above the first stage is a part of its own.
func splitStages(def []byte) [][]byte {
	var parts [][]byte
	start := 0
	for _, loc := range stageStart.FindAllIndex(def, -1) {
		if loc[0] > start {
			parts = append(parts, def[start:loc[0]])
			start = loc[0]
		}
	}
	return append(parts, def[start:])
}

// parseUpstreams returns the bootstrap of each stage that has an upstream, in stage order.
func parseUpstreams(def []byte) []bootstrap {
	var out []bootstrap
	for _, stage := range splitStages(def) {
		if boot := parseBootstrap(stage); boot.remote() {
			out = append(out, boot)
		}
	}
	return out
}

// parseBootstrap reads the Bootstrap and From headers of one stage, stopping at
// the first %section and dropping a trailing # comment, as Apptainer does.
func parseBootstrap(stage []byte) bootstrap {
	var b bootstrap
	scanner := bufio.NewScanner(bytes.NewReader(stage))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line, _, _ := strings.Cut(strings.TrimSpace(scanner.Text()), "#")
		// A From: inside %post is shell text, not a directive.
		if strings.HasPrefix(line, "%") {
			break
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "bootstrap":
			b.Agent = strings.ToLower(strings.TrimSpace(value))
		case "from":
			b.From = strings.TrimSpace(value)
		}
	}
	return b
}

// remote reports whether this bootstrap pulls from an OCI registry, the one kind
// with an upstream digest to record. Every other agent has no upstream, or a local one.
func (b bootstrap) remote() bool {
	switch b.Agent {
	case "docker", "oras":
		return b.From != ""
	}
	return false
}

// pinned returns From with its tag replaced by digest. A reference that already
// names one is returned as-is.
func (b bootstrap) pinned(digest string) string {
	if digest == "" || !strings.HasPrefix(digest, "sha256:") {
		return b.From
	}
	if strings.Contains(b.From, "@") {
		return b.From
	}
	name := b.From
	// A colon is only a tag separator after the last slash; before it, it is a
	// registry port.
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name = name[:i]
	}
	return name + "@" + digest
}

// captureSynthesizedRecipe adopts a synthesized definition as the artifact's recipe when the build had no source of its own — the scheme:// path, where nothing was read from disk.
//   - Without it such an image would carry no keys.
//   - The generated header carries a build date and still hashes stably, since whole-line comments never reach a preimage.
func (b *BuildObject) captureSynthesizedRecipe(path string, data []byte) {
	if b.spec.Source.BuildType() != "" {
		return
	}
	b.spec.Source.Definition = &DefinitionSource{
		File: SourceFile{Name: filepath.Base(path), Data: data},
	}
	b.embedSource(SourceFile{Name: meta.RecipeFileName, Data: data})
}

// pinDefinition rewrites the From: of each stage with an upstream to name its digest, and reports whether anything changed.
//   - from holds one entry for each such stage, in stage order.
func pinDefinition(def []byte, from []meta.From) ([]byte, bool) {
	var out []byte
	changed, next := false, 0
	for _, stage := range splitStages(def) {
		if boot := parseBootstrap(stage); boot.remote() && next < len(from) {
			if pinned, ok := pinStage(stage, boot, from[next].Digest); ok {
				stage, changed = pinned, true
			}
			next++
		}
		out = append(out, stage...)
	}
	return out, changed
}

// pinStage rewrites the From: lines of one stage's header to name digest, and reports whether it did.
func pinStage(stage []byte, boot bootstrap, digest string) ([]byte, bool) {
	pinned := boot.pinned(digest)
	if pinned == boot.From {
		return stage, false
	}
	lines := strings.Split(string(stage), "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "%") {
			break
		}
		key, _, ok := strings.Cut(line, ":")
		if ok && strings.ToLower(strings.TrimSpace(key)) == "from" {
			lines[i] = "From: " + pinned
		}
	}
	return []byte(strings.Join(lines, "\n")), true
}

// resolveUpstream records what each stage's bootstrap reference points at right
// now, before Apptainer pulls it.
//
// It never fails the build: an unreachable registry is recorded as
// meta.Unrecorded, so the gap is visible rather than silent.
func (b *BuildObject) resolveUpstream(ctx context.Context, def []byte) {
	// A locked rebuild bootstraps from the digests the lock recorded. Resolving
	// the references again would follow a tag that has since moved, which is the
	// one thing a pinned rebuild exists to prevent.
	if b.spec.Source.Definition == nil || b.locked {
		return
	}

	var from []meta.From
	for _, boot := range parseUpstreams(def) {
		entry := meta.From{Bootstrap: boot.Agent, Ref: boot.From, Digest: meta.Unrecorded}
		digest, err := registry.Resolve(ctx, boot.From)
		if err != nil {
			logging.FromContext(ctx).Warn("Could not resolve the upstream image; building without a pinned base",
				"from", boot.From, "err", err)
		} else {
			entry.Digest = digest
			logging.FromContext(ctx).Info("Resolved upstream image", "from", boot.From, "digest", digest)
		}
		from = append(from, entry)
	}
	b.spec.Source.Definition.From = from
}

package build

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
)

func TestParseBootstrap(t *testing.T) {
	tests := []struct {
		name        string
		def         string
		agent, from string
	}{
		{"plain", "Bootstrap: docker\nFrom: ubuntu:24.04\n", "docker", "ubuntu:24.04"},
		{"case and spacing", "bootstrap:  Docker \nFROM:\tubuntu:24.04\n", "docker", "ubuntu:24.04"},
		{"headers before", "#DESC:x\nBootstrap: docker\nFrom: alpine:3.20\n", "docker", "alpine:3.20"},
		{"no upstream", "Bootstrap: scratch\n", "scratch", ""},
		{"trailing comment", "Bootstrap: docker # hub\nFrom: ubuntu:24.04   # LTS\n", "docker", "ubuntu:24.04"},
		// A From: inside a section is shell text, not a directive.
		{"from in a section", "Bootstrap: docker\nFrom: ubuntu:24.04\n%post\nFrom: not-a-directive\n", "docker", "ubuntu:24.04"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseBootstrap([]byte(tt.def))
			if got.Agent != tt.agent || got.From != tt.from {
				t.Errorf("got %+v, want {%s %s}", got, tt.agent, tt.from)
			}
		})
	}
}

// Stages are split where Apptainer splits them, and only a stage with an upstream is listed.
func TestParseUpstreams(t *testing.T) {
	for _, tt := range []struct {
		name, def string
		want      []string
	}{
		{"two stages", "#DESC:x\nBootstrap: docker\nFrom: gcc:13\nStage: one\n%post\n  make\n\nbootstrap: docker\nFrom: ubuntu:24.04\n", []string{"gcc:13", "ubuntu:24.04"}},
		{"a stage with no upstream", "Bootstrap: localimage\nFrom: /tmp/x.sif\nBootstrap: docker\nFrom: alpine:3.20\n", []string{"alpine:3.20"}},
		// Apptainer starts a stage at such a line wherever it is.
		{"inside a section", "Bootstrap: docker\nFrom: a:1\n%post\ncat <<E\nBootstrap: docker\nFrom: b:1\nE\n", []string{"a:1", "b:1"}},
		{"indented inside a section", "Bootstrap: docker\nFrom: a:1\n%post\n  Bootstrap: docker\n  From: b:1\n", []string{"a:1"}},
		// Apptainer refuses to build this: the From: is above the stage it was meant for.
		{"from above its bootstrap", "From: a:1\nBootstrap: docker\n", nil},
	} {
		var got []string
		for _, boot := range parseUpstreams([]byte(tt.def)) {
			got = append(got, boot.From)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: upstreams = %q, want %q", tt.name, got, tt.want)
		}
		if joined := string(bytes.Join(splitStages([]byte(tt.def)), nil)); joined != tt.def {
			t.Errorf("%s: the stages join to %q", tt.name, joined)
		}
	}
}

func TestBootstrapRemote(t *testing.T) {
	tests := []struct {
		def    string
		remote bool
	}{
		{"Bootstrap: docker\nFrom: ubuntu:24.04\n", true},
		{"Bootstrap: oras\nFrom: reg.example.com/img:1\n", true},
		{"Bootstrap: scratch\n", false},
		{"Bootstrap: localimage\nFrom: /tmp/x.sif\n", false},
		{"Bootstrap: debootstrap\nOSVersion: noble\n", false},
		// An agent that pulls, with nothing to pull.
		{"Bootstrap: docker\n", false},
	}
	for _, tt := range tests {
		if got := parseBootstrap([]byte(tt.def)).remote(); got != tt.remote {
			t.Errorf("%q: remote = %v, want %v", tt.def, got, tt.remote)
		}
	}
}

// A stage that bootstraps from library or shub is refused, wherever it is in the definition.
func TestCheckBootstrapAgents(t *testing.T) {
	for _, def := range []string{
		"Bootstrap: library\nFrom: ubuntu:24.04\n",
		"Bootstrap: docker\nFrom: gcc:13\nBootstrap: SHUB\nFrom: a/b\n",
	} {
		if err := checkBootstrapAgents([]byte(def)); !errors.Is(err, ErrUnsupportedBootstrap) {
			t.Errorf("%q: err = %v, want ErrUnsupportedBootstrap", def, err)
		}
	}
	for _, def := range []string{"Bootstrap: docker\nFrom: ubuntu:24.04\n", "Bootstrap: yum\n", "%post\n  echo Bootstrap: library\n"} {
		if err := checkBootstrapAgents([]byte(def)); err != nil {
			t.Errorf("%q: err = %v, want nil", def, err)
		}
	}
}

func TestPinned(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	tests := []struct{ from, want string }{
		{"ubuntu:24.04", "ubuntu@" + digest},
		{"docker.io/library/ubuntu:24.04", "docker.io/library/ubuntu@" + digest},
		{"ubuntu", "ubuntu@" + digest},
		// A port is not a tag.
		{"reg.example.com:5000/img", "reg.example.com:5000/img@" + digest},
		{"reg.example.com:5000/img:1.2", "reg.example.com:5000/img@" + digest},
		// Already pinned: nothing to do.
		{"ubuntu@" + digest, "ubuntu@" + digest},
	}
	for _, tt := range tests {
		if got := (bootstrap{Agent: "docker", From: tt.from}).pinned(digest); got != tt.want {
			t.Errorf("pinned(%q) = %q, want %q", tt.from, got, tt.want)
		}
	}
}

// The definition handed to Apptainer names the resolved digest, so an upstream
// retagged mid-build cannot leave the record describing bytes it does not hold.
func TestPinDefinition(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	def := []byte("#DESC:x\nBootstrap: docker\nFrom: ubuntu:24.04\n\n%post\n    echo hi\n")

	pins := func(digests ...string) (from []meta.From) {
		for _, d := range digests {
			from = append(from, meta.From{Digest: d})
		}
		return from
	}
	got, changed := pinDefinition(def, pins(digest))
	if !changed {
		t.Fatal("the definition was not pinned")
	}
	text := string(got)
	if !strings.Contains(text, "From: ubuntu@"+digest) {
		t.Errorf("From: was not pinned:\n%s", text)
	}
	if !strings.Contains(text, "%post\n    echo hi\n") {
		t.Errorf("the body was disturbed:\n%s", text)
	}

	t.Run("each stage takes its own", func(t *testing.T) {
		second := "sha256:" + strings.Repeat("b", 64)
		def := "Bootstrap: docker\nFrom: gcc:13\n%post\n  make\nBootstrap: localimage\nFrom: x.sif\nBootstrap: docker\nFrom: ubuntu:24.04 # final\n"
		want := "Bootstrap: docker\nFrom: gcc@" + digest + "\n%post\n  make\nBootstrap: localimage\nFrom: x.sif\nBootstrap: docker\nFrom: ubuntu@" + second + "\n"
		if out, changed := pinDefinition([]byte(def), pins(digest, second)); !changed || string(out) != want {
			t.Errorf("pinned = %q, want %q", out, want)
		}
		// An unresolved stage keeps its tag, and the next one still takes its own digest.
		out, _ := pinDefinition([]byte(def), pins(meta.Unrecorded, second))
		if !strings.Contains(string(out), "From: gcc:13\n") || !strings.Contains(string(out), "From: ubuntu@"+second) {
			t.Errorf("pinned = %q", out)
		}
	})

	t.Run("nothing to pin", func(t *testing.T) {
		for _, tt := range []struct {
			name, def string
			from      []meta.From
		}{
			{"no digest", "Bootstrap: docker\nFrom: ubuntu:24.04\n", nil},
			{"unresolved", "Bootstrap: docker\nFrom: ubuntu:24.04\n", pins(meta.Unrecorded)},
			{"not a registry", "Bootstrap: scratch\n", pins(digest)},
			{"already pinned", "Bootstrap: docker\nFrom: ubuntu@" + digest + "\n", pins(digest)},
		} {
			if out, changed := pinDefinition([]byte(tt.def), tt.from); changed {
				t.Errorf("%s: rewrote the definition:\n%s", tt.name, out)
			}
		}
	})
}

// docker and oras serve different images under one name, so the Bootstrap:
// directive is recorded. It stays out of the key, where the digest already
// distinguishes them.
func TestUpstreamRecordsTheBootstrap(t *testing.T) {
	tests := []struct {
		def  string
		want string
	}{
		{"Bootstrap: docker\nFrom: alpine:3.20\n", "docker://alpine:3.20"},
		{"Bootstrap: oras\nFrom: reg.io/img:1\n", "oras://reg.io/img:1"},
	}
	for _, tt := range tests {
		b := parseBootstrap([]byte(tt.def))
		from := meta.From{Bootstrap: b.Agent, Ref: b.From}
		if got := from.URI(); got != tt.want {
			t.Errorf("URI() = %q, want %q", got, tt.want)
		}
	}
}

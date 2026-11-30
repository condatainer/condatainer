package recipe

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
)

// A recipe builds where its sources are. No source and noarch build anywhere.
func TestBuildableOn(t *testing.T) {
	tests := []struct {
		arch    string
		text    string
		wantErr bool
	}{
		{"arm64", "echo\n", false},
		{"arm64", "#SOURCE: jar arch=noarch url=https://a\necho\n", false},
		{"amd64", "#SOURCE: bin arch=amd64 url=https://a\necho\n", false},
		{"arm64", "#SOURCE: bin arch=amd64 url=https://a\necho\n", true},
		{"arm64", "#SOURCE: bin arch=amd64,arm64 prompt=p\necho\n", false},
	}
	for _, tt := range tests {
		rec := parse(t, "jq/1.7", tt.text)
		err := rec.BuildableOn(tt.arch)
		if tt.wantErr != (err != nil) || tt.wantErr && !errors.Is(err, ErrUnsupportedArch) {
			t.Errorf("%q on %s: err = %v, wantErr %v", tt.text, tt.arch, err, tt.wantErr)
		}
	}
}

// The index stores type only for a #TYPE: that changes what DeriveType gives, and reading it back gives the recipe's type either way.
func TestIndexStoresOnlyAnUnexpectedType(t *testing.T) {
	for _, tc := range []struct {
		path, text string
		stored     bool
		want       artifact.Type
	}{
		{"recipes/tool/1.0", "echo\n", false, artifact.TypeApp},
		{"recipes/tool/1.0", "#TYPE: app\necho\n", false, artifact.TypeApp},
		{"recipes/tool/1.0", "#TYPE: data\necho\n", true, artifact.TypeData},
		{"recipes/grch38/genome/x", "echo\n", false, artifact.TypeData},
		{"recipes/ubuntu24/base.def", "Bootstrap: docker\n", false, artifact.TypeOS},
	} {
		rec := parse(t, tc.path, tc.text)
		data, err := json.Marshal(rec.Entry)
		if err != nil {
			t.Fatal(err)
		}
		if stored := bytes.Contains(data, []byte(`"type"`)); stored != tc.stored {
			t.Errorf("%s %q: index %s, want type stored = %v", tc.path, tc.text, data, tc.stored)
		}
		var read Entry
		if err := json.Unmarshal(data, &read); err != nil {
			t.Fatal(err)
		}
		read.Derive(rec.Name)
		if read.Type != tc.want || read.Type != rec.Type {
			t.Errorf("%s %q: read back %s, recipe %s, want %s", tc.path, tc.text, read.Type, rec.Type, tc.want)
		}
	}
}

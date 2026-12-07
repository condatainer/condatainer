package mount

import (
	"errors"
	"strings"
	"testing"
)

// A bind is host[:container[:ro|rw]], and host::ro is host:host:ro.
func TestParseBind(t *testing.T) {
	for spec, want := range map[string]string{
		"/src":       "/src",
		"data":       "data",
		"/src:/x":    "/src:/x",
		"/src:/x:ro": "/src:/x:ro",
		"/src:/x:rw": "/src:/x:rw",
		"/src::ro":   "/src:/src:ro",
		"/src::rw":   "/src:/src:rw",
		"/$a:/${b}":  "/$a:/${b}",
	} {
		if b, err := ParseBind(spec); err != nil || b.String() != want {
			t.Errorf("ParseBind(%q) = %q, %v, want %q", spec, b, err, want)
		}
	}
	for _, spec := range []string{"", ":/work", "/src:", "/src::", "/src:ro", "/src:x", "data::ro", "/src:/x:ro,rw",
		"/a,/b", "/src:/x:image-src=/", "/src::/x", "/src:/x:ro:rw"} {
		if _, err := ParseBind(spec); !errors.Is(err, ErrBind) {
			t.Errorf("ParseBind(%q) = %v, want it refused", spec, err)
		}
	}
}

// Only $VAR and ${VAR} use a $, and what a variable decides is checked once it is filled in.
func TestParseVarBind(t *testing.T) {
	for _, spec := range []string{"$A", "${A}/x:/y", "/src:$DEST", "/src:${DEST}/y", "/src:/x:$MODE", "$A::ro"} {
		if _, err := ParseVarBind(spec); err != nil {
			t.Errorf("ParseVarBind(%q) = %v", spec, err)
		}
	}
	for _, spec := range []string{"${A:-x}:/y", "$(pwd):/y", "$1:/y", "$$A:/y", "/a$:/y", "${A:/y"} {
		if _, err := ParseVarBind(spec); !errors.Is(err, ErrBindVar) {
			t.Errorf("ParseVarBind(%q) = %v, want the $ refused", spec, err)
		}
	}
	for _, spec := range []string{"/src:x/$DEST", "rel/$A::ro", "$A:ro"} {
		if _, err := ParseVarBind(spec); !errors.Is(err, ErrBind) {
			t.Errorf("ParseVarBind(%q) = %v, want it refused", spec, err)
		}
	}
}

// Each part is filled in on its own, and a variable that cannot be used is named.
func TestBindSpecFill(t *testing.T) {
	env := map[string]string{"A": "/data", "B_1": "x y$z", "EMPTY": "", "COLON": "/a:/b", "COMMA": "/a,/b", "REL": "x", "MODE": "ro"}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }
	for spec, want := range map[string]string{
		"$A/ref:/ref":        "/data/ref:/ref",
		"${A}/${B_1}::ro":    "/data/x y$z:/data/x y$z:ro",
		"/src:$A:${MODE}":    "/src:/data:ro",
		"/plain:/p":          "/plain:/p",
		"$A:/x/$REL/$REL:rw": "/data:/x/x/x:rw",
	} {
		b, err := ParseVarBind(spec)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := b.Fill(lookup); err != nil || got.String() != want {
			t.Errorf("Fill(%q) = %q, %v, want %q", spec, got, err, want)
		}
	}
	for spec, want := range map[string]string{
		"$NOPE/x:/y": "$NOPE is not set",
		"/x:$EMPTY":  "$EMPTY is empty",
		"$COLON":     "$COLON holds",
		"$COMMA:/y":  "$COMMA holds",
		"/x:$REL":    "not absolute",
		"/x:/y:$REL": "ro or rw",
	} {
		b, err := ParseVarBind(spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Fill(lookup); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Fill(%q) = %v, want %q", spec, err, want)
		}
	}
}

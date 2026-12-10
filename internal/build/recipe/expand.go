package recipe

import (
	"fmt"
	"maps"
	"strings"
)

// Expand resolves a template recipe to one concrete variant.
//   - Every placeholder must have a value: a missing one is an error, since a token left standing would run with {{gencode_version}} in a URL.
//   - Text keeps its {{placeholder}} tokens, because it is what the artifact embeds and a rebuild starts from.
//   - Rendered carries the substituted copy the build runs.
//   - The variant is recorded as its selected values in PH, and the values its #VAR: lines give them in Vars.
func Expand(r *Recipe, vars map[string]string) (*Recipe, error) {
	if !r.IsTemplate {
		return nil, fmt.Errorf("%s is not a template", r.Name)
	}
	t := NewTemplate(r.TargetTemplate)
	name, err := t.Fill(vars)
	if err != nil {
		return nil, err
	}

	derived, err := r.varsFor(vars)
	if err != nil {
		return nil, err
	}
	// The headers read without building take the choices alone; what a build reads takes the #VAR: values too.
	fill := maps.Clone(vars)
	maps.Copy(fill, derived)

	out := *r
	out.Name = name
	out.IsTemplate = false
	out.TargetTemplate = r.TargetTemplate
	out.Description = ReplaceVars(r.Description, vars)
	out.Rendered = []byte(ReplaceVars(string(r.Text), fill))

	// PH keeps the chosen value per placeholder: what the artifact records as
	// the vars it was built with.
	out.PH = make(map[string][]string, len(t.Names()))
	for _, key := range t.Names() {
		out.PH[key] = []string{vars[key]}
	}
	out.Axes, out.PHDefault = nil, nil
	out.VarLines, out.Vars = nil, derived

	out.Deps = make([]string, len(r.Deps))
	for i, dep := range r.Deps {
		out.Deps[i] = ReplaceVars(dep, vars)
	}

	out.Env = make([]EnvVar, len(r.Env))
	for i, env := range r.Env {
		env.Segments = expandSegments(env.Segments, fill)
		env.Note = ReplaceVars(env.Note, fill)
		out.Env[i] = env
	}

	// A source URL is where a template varies most: one recipe covers the whole
	// grid and its URL carries the release, so the name is all that survives
	// expansion unchanged.
	out.Inputs = make([]Input, len(r.Inputs))
	for i, src := range r.Inputs {
		src.URL, src.Prompt = ReplaceVars(src.URL, fill), ReplaceVars(src.Prompt, fill)
		out.Inputs[i] = src
	}

	out.Tests = make([]string, len(r.Tests))
	for i, test := range r.Tests {
		out.Tests[i] = ReplaceVars(test, fill)
	}
	return &out, nil
}

// ReplaceVars substitutes {{name}} for each var. Only a name written in double braces is touched,
// so a shell ${VAR} or a single brace in the body is left alone.
func ReplaceVars(s string, vars map[string]string) string {
	if s == "" || len(vars) == 0 {
		return s
	}
	for name, value := range vars {
		s = strings.ReplaceAll(s, "{{"+name+"}}", value)
	}
	return s
}

// expandSegments turns resolved tokens into literals. {prefix} has no var and
// survives, since where the payload mounts is not known until it is loaded.
func expandSegments(in []Segment, vars map[string]string) []Segment {
	out := make([]Segment, 0, len(in))
	for _, s := range in {
		if v, ok := vars[s.Text]; s.IsToken && ok {
			s = Segment{Text: v}
		}
		out = append(out, s)
	}
	return out
}

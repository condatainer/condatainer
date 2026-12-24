package archive

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
)

// Recipe is a build recipe for an app that ships as an archive or a program. An empty field writes no line.
type Recipe struct {
	Desc string
	URL  string
	// Target is the #TARGET: line. A recipe without one is typed as an app, and is named when it is built.
	Target string
	// Versions are the #PH: values of the {{version}} in Target.
	Versions   []string
	Inputs     []Source
	AutoUpdate string
	// Step is the shell step that unpacks the input.
	Step string
}

// Source is where the file for one architecture comes from: a link, or a question that asks for it.
type Source struct {
	Arch   recipe.Arch
	URL    string
	Prompt string
}

// plainName is a file name that a prompt can hold as it is.
var plainName = regexp.MustCompile(`^[A-Za-z0-9 ._+~()-]+$`)

// SourceOf is the Source of the file called name, which came from link, or from this machine when link is empty.
//   - A link with a query or a password may hold a secret, and the recipe is embedded in the image, so it is asked for instead.
//   - So is a link that a header line cannot hold as it is.
func SourceOf(arch recipe.Arch, name, link string) Source {
	link, _, _ = strings.Cut(link, "#")
	u, err := url.Parse(link)
	if link != "" && err == nil && u.User == nil && !strings.ContainsAny(link, "?{}'\" \t") {
		return Source{Arch: arch, URL: link}
	}
	if !plainName.MatchString(name) {
		name = "the app's archive"
	}
	return Source{Arch: arch, Prompt: "Link or path of " + name}
}

// Text is the recipe file.
func (r Recipe) Text() string {
	var b strings.Builder
	line := func(key, value string) {
		if value != "" {
			fmt.Fprintf(&b, "#%s: %s\n", key, value)
		}
	}
	b.WriteString("#!/bin/bash\n")
	line("DESC", r.Desc)
	line("URL", r.URL)
	if r.Target != "" {
		line("TARGET", r.Target)
	} else {
		line("TYPE", "app")
	}
	if len(r.Versions) > 0 {
		b.WriteString("\n")
		line("PH", "version sort=down values="+strings.Join(r.Versions, ","))
	}
	if len(r.Inputs) > 0 {
		b.WriteString("\n")
	}
	for _, in := range r.Inputs {
		from := "url=" + in.URL
		if in.URL == "" {
			from = "prompt='" + strings.ReplaceAll(in.Prompt, "'", "''") + "'"
		}
		line("INPUT", Input+" arch="+string(in.Arch)+" "+from)
	}
	if r.AutoUpdate != "" {
		b.WriteString("\n")
		line("AUTOUPDATE", r.AutoUpdate)
	}
	b.WriteString("\n")
	b.WriteString(r.Step)
	return b.String()
}

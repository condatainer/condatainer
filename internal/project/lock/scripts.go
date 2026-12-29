package lock

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// ScriptStatus is whether a script that names an overlay is locked.
type ScriptStatus struct {
	// Script is the path relative to the root.
	Script string `json:"script"`
	Locked bool   `json:"locked"`
	// Problems says why it is not locked, a line for each overlay or header.
	Problems []string `json:"problems,omitempty"`
}

// ScriptStatuses lists the scanned scripts that name an overlay or have a header that cannot be read, sorted by path.
//   - A script is locked when every overlay it names has a pin and its headers have no problem.
func ScriptStatuses(l *Lock, verified *Verified, scanned *ScanResult) []ScriptStatus {
	problems := map[string][]string{}
	add := func(script string, found ...string) { problems[script] = append(problems[script], found...) }
	for _, request := range scanned.Requests {
		var found []string
		if !request.Kind.Pinnable() {
			reason := " is outside the project"
			if request.Kind == KindWritable {
				reason = " is writable"
			}
			found = []string{request.Path + reason}
		} else if _, _, ok := MatchPin(l, verified, request); !ok {
			found = []string{request.Declaration() + " not pinned"}
		}
		for _, script := range request.Scripts {
			add(script, found...)
		}
	}
	for _, f := range scanned.Findings {
		// An overlay that cannot be pinned is one finding, already listed above for every script that names it.
		if slices.ContainsFunc(scanned.Requests, func(r Request) bool {
			return !r.Kind.Pinnable() && r.first.Script == f.Script && r.first.Line == f.Line && r.first.Text == f.Text
		}) {
			continue
		}
		reason := f.Reason
		if f.Line > 0 {
			reason = fmt.Sprintf("line %d: %s", f.Line, f.Reason)
		}
		add(f.Script, reason)
	}
	out := make([]ScriptStatus, 0, len(problems))
	for script, found := range problems {
		out = append(out, ScriptStatus{Script: script, Locked: len(found) == 0, Problems: found})
	}
	slices.SortFunc(out, func(a, b ScriptStatus) int { return strings.Compare(a.Script, b.Script) })
	return out
}

// LeftOut is why the lock does not read a path.
type LeftOut struct {
	// By is the file whose line ignores it, relative to the root, or "" when a fixed rule leaves it out.
	By string `json:"by,omitempty"`
	// Reason is that line, or the fixed rule in words.
	Reason string `json:"reason"`
}

// WhyLeftOut returns why the lock does not read the slash-separated path under root, or nil when it does.
//   - It applies the rules `Scan` walks with, to the path and each directory above it. The first one left out decides.
//   - unread is told of a `.gitignore` that cannot be read, which then has no rules.
func WhyLeftOut(root, rel string, isDir bool, unread func(error)) (*LeftOut, error) {
	if rel == "." {
		return nil, nil
	}
	m, err := newMembers(root, nil)
	if err != nil {
		return nil, err
	}
	m.unread = unread
	parts := strings.Split(rel, "/")
	for i, name := range parts {
		at, dir := strings.Join(parts[:i+1], "/"), isDir || i < len(parts)-1
		switch {
		case linkedBelow(root, at):
			return &LeftOut{Reason: at + " is a symbolic link"}, nil
		case dir && (m.skip[name] || strings.HasPrefix(name, ".")):
			return &LeftOut{Reason: at + "/ is never read"}, nil
		}
		file, line, err := m.gitIgnoredBy(at, dir)
		if err != nil {
			return nil, err
		}
		if file != "" {
			return &LeftOut{By: file, Reason: line}, nil
		}
		if rules := m.extra.matching(at, dir); len(rules) > 0 {
			return &LeftOut{By: path.Join(DirName, IgnoreFileName), Reason: rules[0].text}, nil
		}
	}
	return nil, nil
}

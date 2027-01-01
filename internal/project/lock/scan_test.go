package lock

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, root, rel, body string) string {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o664); err != nil {
		t.Fatal(err)
	}
	return path
}

func scan(t *testing.T, root string) *ScanResult {
	t.Helper()
	result, err := Scan(root, ScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func keys(result *ScanResult) []string {
	out := make([]string, 0, len(result.Requests))
	for _, request := range result.Requests {
		out = append(out, request.Key)
	}
	return out
}

func find(t *testing.T, result *ScanResult, key string) Request {
	t.Helper()
	for _, request := range result.Requests {
		if request.Key == key {
			return request
		}
	}
	t.Fatalf("no request %q in %v", key, keys(result))
	return Request{}
}

func TestScanFindsDeclarationsAcrossScripts(t *testing.T) {
	root := t.TempDir()
	write(t, root, "analysis.sh", "#!/bin/bash\n#DEP: star/2.7.11b\n#DEP: cutadapt/5.0\nstar --version\n")
	write(t, root, "scripts/align.bash", "#!/bin/bash\n#DEP: star/2.7.11b\n#DEP: grch38/genome/gencode49\nalign\n")

	result := scan(t, root)
	want := []string{"cutadapt/5.0", "grch38/genome/gencode49", "star/2.7.11b"}
	got := keys(result)
	if len(got) != len(want) {
		t.Fatalf("requests = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("requests = %v, want %v (sorted)", got, want)
		}
	}
	star := find(t, result, "star/2.7.11b")
	if len(star.Scripts) != 2 || star.Scripts[0] != "analysis.sh" || star.Scripts[1] != "scripts/align.bash" {
		t.Errorf("star scripts = %v, want both, sorted", star.Scripts)
	}
	if star.Kind != KindName || star.Dep.Name != "star" || star.Dep.Version != "2.7.11b" {
		t.Errorf("star request = %#v", star)
	}
	data := find(t, result, "grch38/genome/gencode49")
	if data.Dep.Name != "grch38/genome" || data.Dep.Version != "gencode49" {
		t.Errorf("a slash-carrying name was mis-split: %#v", data.Dep)
	}
}

// A declaration that breaks the character rule is a finding that names the character.
func TestScanRejectsAnInvalidName(t *testing.T) {
	root := t.TempDir()
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: star/2.7.11b>=2.7.0\nrun\n")

	result := scan(t, root)
	if len(result.Requests) != 0 || len(result.Findings) != 1 {
		t.Fatalf("requests = %v, findings = %#v; want the declaration refused", keys(result), result.Findings)
	}
	if !strings.Contains(result.Findings[0].Reason, "'>' is not allowed") {
		t.Errorf("finding does not name the character: %q", result.Findings[0].Reason)
	}
}

// Only the header block declares. A declaration below the first command, or inside a
// heredoc that writes another script, is not the script's own.
func TestScanReadsTheHeaderOnly(t *testing.T) {
	root := t.TempDir()
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: star/2.7.11b\necho hello\n#DEP: cutadapt/5.0\ncat <<'END' > out.sh\n#DEP: bwa/0.7\nEND\n")

	result := scan(t, root)
	if got := keys(result); len(got) != 1 || got[0] != "star/2.7.11b" {
		t.Fatalf("requests = %v, want only the header's", got)
	}
	if len(result.Findings) != 0 {
		t.Errorf("findings = %#v, want none", result.Findings)
	}
}

// A run script has no placeholder, so a {KEY} in a #DEP: name breaks the character rule, and the scan reports it and pins nothing.
func TestScanReportsAPlaceholderDeclaration(t *testing.T) {
	root := t.TempDir()
	write(t, root, "helper.sh", "#!/bin/bash\n#DEP: igv/{IGV}\nrun\n")

	result := scan(t, root)
	if got := keys(result); len(got) != 0 {
		t.Errorf("requests = %v, want none", got)
	}
	if len(result.Findings) != 1 || result.Findings[0].Line != 2 || !strings.Contains(result.Findings[0].Reason, `"{IGV}" starts with '{'`) {
		t.Errorf("findings = %#v, want line 2 refused by the character rule", result.Findings)
	}
}

func TestScanClassifiesPathDeclarations(t *testing.T) {
	root := t.TempDir()
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: ./overlays/tool.sqf\n#DEP: env.img\n#DEP: base.sif\nrun\n")

	result := scan(t, root)
	sqf := find(t, result, PathPrefix+"overlays/tool.sqf")
	if sqf.Kind != KindPath || sqf.Path != "overlays/tool.sqf" {
		t.Errorf("sqf request = %#v", sqf)
	}
	if !sqf.Kind.Pinnable() {
		t.Errorf("a project .sqf must be pinnable")
	}
	img := find(t, result, PathPrefix+"env.img")
	if img.Kind != KindWritable || img.Kind.Pinnable() {
		t.Errorf("img request = %#v, want an unpinnable writable", img)
	}
	// A .sif is root-only, not writable, so it classifies like a .sqf here —
	// candidateFromPath is what actually refuses it, with the clearer
	// "only .sqf can be pinned" message.
	sif := find(t, result, PathPrefix+"base.sif")
	if sif.Kind != KindPath || !sif.Kind.Pinnable() {
		t.Errorf("sif request = %#v", sif)
	}
}

// A `##` note is a comment and never changes what a declaration means. Nothing
// in a script can silence an unpinnable dependency: freezing it is the only way
// to close one.
func TestScanTreatsANoteAsAComment(t *testing.T) {
	root := t.TempDir()
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: env.img  ## the scratch environment\nrun\n")

	result := scan(t, root)
	if img := find(t, result, PathPrefix+"env.img"); img.Kind != KindWritable {
		t.Fatalf("img request = %#v", img)
	}
	if len(result.Findings) != 1 {
		t.Fatalf("findings = %#v, want the writable declaration reported", result.Findings)
	}
	if !strings.Contains(result.Findings[0].Reason, "overlay freeze") {
		t.Errorf("the finding does not point at freeze: %q", result.Findings[0].Reason)
	}
}

func TestScanSkipsGeneratedAndExcludedDirectories(t *testing.T) {
	root := t.TempDir()
	write(t, root, "keep.sh", "#!/bin/bash\n#DEP: star/2.7.11b\nrun\n")
	write(t, root, ".git/hooks/pre-commit.sh", "#!/bin/bash\n#DEP: never/1.0\nrun\n")
	write(t, root, "cnt-lock/stale.sh", "#!/bin/bash\n#DEP: never/2.0\nrun\n")
	write(t, root, "vendor/dep.sh", "#!/bin/bash\n#DEP: never/3.0\nrun\n")

	result, err := Scan(root, ScanOptions{ExcludeDirs: []string{"vendor"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(result); len(got) != 1 || got[0] != "star/2.7.11b" {
		t.Fatalf("requests = %v, want only the kept script", got)
	}
}

// A file is a script by its first line and not by its name. Only the interpreter
// lines `run` accepts count.
func TestScanReadsFilesByTheirFirstLine(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.sh", "#!/usr/bin/env bash\n#DEP: star/2.7.11b\nrun\n")
	write(t, root, "analyze", "#!/usr/bin/env python3\n#DEP: samtools/1.23.1\n")
	write(t, root, "b.bash", "#DEP: never/1.0\n")
	write(t, root, "job.sh", "#!/bin/sh\n#DEP: never/2.0\n")
	write(t, root, "tool.py", "#!/home/josh/venv/bin/python\n#DEP: never/3.0\n")
	write(t, root, "data.txt", "#DEP: never/4.0\n")

	got := keys(scan(t, root))
	want := []string{"samtools/1.23.1", "star/2.7.11b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("requests = %v, want %v", got, want)
	}
}

func TestScanAppliesGitignoreAndTheLockIgnoreList(t *testing.T) {
	root := t.TempDir()
	script := func(rel, dep string) { write(t, root, rel, "#!/bin/bash\n#DEP: "+dep+"\nrun\n") }
	script("keep.sh", "keep/1.0")
	script("venv/bin/a.sh", "never/1.0")
	script("src/venv/b.sh", "never/2.0")
	script("src/gen/c.sh", "never/3.0")
	script("src/gen/keep.sh", "keep/2.0")
	script("tracked/d.sh", "never/4.0")
	script("lib/e.sh", "never/5.0")
	script("lib/skip.sh", "never/6.0")
	write(t, root, ".gitignore", "venv/\n/tracked\n")
	write(t, root, "src/.gitignore", "gen/*\n!gen/keep.sh\n")
	write(t, root, "cnt-lock/ignore", "# kept in git, not in the lock\n/lib\n")

	got := keys(scan(t, root))
	want := []string{"keep/1.0", "keep/2.0"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("requests = %v, want %v", got, want)
	}
}

// A .gitignore that cannot be read is an error, or has no rules for a caller that asks to be told of it.
func TestScanOfAnUnreadableGitignore(t *testing.T) {
	root := t.TempDir()
	write(t, root, "src/run.sh", "#!/bin/bash\n")
	if err := os.Mkdir(filepath.Join(root, "src", ".gitignore"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Scan(root, ScanOptions{}); err == nil || !strings.Contains(err.Error(), "src/.gitignore") {
		t.Errorf("Scan: %v", err)
	}
	var told []string
	unread := func(err error) { told = append(told, err.Error()) }
	if got, err := Scan(root, ScanOptions{Unread: unread}); err != nil || len(got.Scripts) != 1 {
		t.Errorf("Scan = %+v, %v", got, err)
	}
	if member, err := IsMember(root, filepath.Join(root, "src/run.sh"), unread); err != nil || !member {
		t.Errorf("IsMember = %v, %v", member, err)
	}
	if len(told) != 2 || !strings.Contains(told[0], "src/.gitignore") {
		t.Errorf("told %q, want the file once for each", told)
	}
	if _, err := IgnoredByGit(root, "src/run.sh/below"); err == nil {
		t.Error("IgnoredByGit answered without the rules")
	}
}

// Every symlink to a script or a directory is reported, wherever it leads. An ignored one is not.
func TestScanReportsSymlinksItSkips(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write(t, root, "real.sh", "#!/bin/bash\n")
	write(t, root, "src/ignored.sh", "#!/bin/bash\n")
	write(t, root, ".gitignore", "src/ignored.sh\nlink-ignored.sh\n")
	write(t, outside, "elsewhere.sh", "#!/bin/bash\n")
	write(t, outside, "notes.txt", "text\n")
	for name, target := range map[string]string{
		"link-in.sh":      filepath.Join(root, "real.sh"),
		"link-out.sh":     filepath.Join(outside, "elsewhere.sh"),
		"link-ignored.sh": filepath.Join(outside, "elsewhere.sh"),
		"link-text.txt":   filepath.Join(outside, "notes.txt"),
		"link-to-gitnote": filepath.Join(root, "src/ignored.sh"),
		"data":            outside,
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}

	result := scan(t, root)
	if want := []string{"link-in.sh", "link-out.sh", "link-to-gitnote"}; !reflect.DeepEqual(result.SymlinkedScripts, want) {
		t.Errorf("scripts = %v, want %v", result.SymlinkedScripts, want)
	}
	if want := []string{"data"}; !reflect.DeepEqual(result.SymlinkedDirs, want) {
		t.Errorf("dirs = %v, want %v", result.SymlinkedDirs, want)
	}
}

func TestScanRefusesANegationInTheLockIgnoreList(t *testing.T) {
	root := t.TempDir()
	write(t, root, "cnt-lock/ignore", "lib\n!lib/keep.sh\n")
	_, err := Scan(root, ScanOptions{})
	if !errors.Is(err, ErrIgnoreNegation) || !strings.Contains(err.Error(), ".gitignore") {
		t.Fatalf("err = %v", err)
	}
}

func TestIsMemberAsksTheRulesTheScanUses(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"ok.sh", "venv/a.sh", "lib/b.sh", ".hidden/c.sh", "cnt-lock/d.sh", "src/e.sh"} {
		write(t, root, rel, "#!/bin/bash\n")
	}
	write(t, root, ".gitignore", "venv/\n")
	write(t, root, "cnt-lock/ignore", "/lib\n")
	for rel, want := range map[string]bool{
		"ok.sh": true, "src/e.sh": true,
		"venv/a.sh": false, "lib/b.sh": false, ".hidden/c.sh": false, "cnt-lock/d.sh": false,
	} {
		got, err := IsMember(root, filepath.Join(root, rel), nil)
		if err != nil || got != want {
			t.Errorf("%s: member %v, %v; want %v", rel, got, err, want)
		}
	}
	if got, err := IsMember(root, filepath.Join(t.TempDir(), "x.sh"), nil); got || err != nil {
		t.Errorf("a script outside the root: member %v, %v", got, err)
	}
}

// A symlink can point outside the checkout, and a lock describes the checkout.
func TestScanDoesNotFollowSymlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write(t, outside, "external.sh", "#!/bin/bash\n#DEP: never/1.0\nrun\n")
	write(t, root, "keep.sh", "#!/bin/bash\n#DEP: star/2.7.11b\nrun\n")
	if err := os.Symlink(filepath.Join(outside, "external.sh"), filepath.Join(root, "linked.sh")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linkeddir")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	result := scan(t, root)
	if got := keys(result); len(got) != 1 || got[0] != "star/2.7.11b" {
		t.Fatalf("requests = %v, want only the real script", got)
	}
	for _, script := range result.Scripts {
		if script != "keep.sh" {
			t.Errorf("scanned a symlink: %s", script)
		}
	}
}

func TestALinkedRootIsRead(t *testing.T) {
	root := t.TempDir()
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: samtools/1.22\n")
	write(t, root, "old/run.sh", "#!/bin/bash\n")
	write(t, root, ".gitignore", "old/\n")
	link := filepath.Join(t.TempDir(), "proj")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if got := scan(t, link).Scripts; !slices.Equal(got, []string{"run.sh"}) {
		t.Errorf("scripts = %q, want run.sh", got)
	}
	if rules, err := ListIgnored(link, nil); err != nil || len(rules) != 1 || rules[0].Path != "old/" {
		t.Errorf("ignored = %+v, %v, want old/", rules, err)
	}
}

func TestScanReadsTheValueUpToTwoHashes(t *testing.T) {
	root := t.TempDir()
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: star/2.7.11b ## the aligner\nrun\n")

	if got := keys(scan(t, root)); len(got) != 1 || got[0] != "star/2.7.11b" {
		t.Fatalf("requests = %v", got)
	}
}

// A project is where its lock is. Nothing searches a parent, so a subdirectory
// of a project is not a project — that is what keeps a stray cnt-lock/ in $HOME
// from enrolling every script beneath it.
func TestRootAtRequiresTheLockInTheDirectoryItself(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, DirName), 0o775); err != nil {
		t.Fatal(err)
	}
	got, err := RootAt(root)
	if err != nil {
		t.Fatal(err)
	}
	if resolved, _ := filepath.EvalSymlinks(got); resolved != mustEval(t, root) {
		t.Fatalf("RootAt = %q, want %q", got, root)
	}

	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0o775); err != nil {
		t.Fatal(err)
	}
	if _, err := RootAt(deep); !errors.Is(err, ErrNoProject) {
		t.Fatalf("RootAt(subdirectory) = %v, want ErrNoProject", err)
	}
	if _, err := RootAt(t.TempDir()); !errors.Is(err, ErrNoProject) {
		t.Fatalf("RootAt(unrelated) = %v, want ErrNoProject", err)
	}
}

// With no name the nearest project above is taken. A named directory is never walked past.
func TestRootForSearchesAboveOnlyWithNoName(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, DirName), 0o775); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(root, "child")
	if err := os.MkdirAll(child, 0o775); err != nil {
		t.Fatal(err)
	}
	got, err := RootFor("", child)
	if err != nil || mustEval(t, got) != mustEval(t, root) {
		t.Fatalf("RootFor from a subdirectory = (%q, %v), want %q", got, err, root)
	}
	if _, err := RootFor(child, root); !errors.Is(err, ErrNoProject) {
		t.Fatalf("RootFor naming a subdirectory = %v, want ErrNoProject", err)
	}
}

func TestLoadTreatsAMissingLockAsEmpty(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, DirName), 0o775); err != nil {
		t.Fatal(err)
	}
	l, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if l.SchemaVersion != SchemaVersion || len(l.Pins) != 0 {
		t.Fatalf("Load = %#v", l)
	}
}

func mustEval(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	return resolved
}

// An external .sqf cannot be a restore destination — restore does not own that
// path — so it is unpinnable like a writable .img rather than lockable.
func TestScanClassifiesExternalPathsAsUnpinnable(t *testing.T) {
	root := t.TempDir()
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: /shared/lab/genome.sqf\n"+
		"#DEP: ../outside/tool.sqf\n"+
		"#DEP: overlays/inside.sqf\nrun\n")

	result := scan(t, root)
	absolute := find(t, result, PathPrefix+"/shared/lab/genome.sqf")
	if absolute.Kind != KindExternal || absolute.Kind.Pinnable() {
		t.Errorf("absolute path = %#v, want an unpinnable external", absolute)
	}
	climbing := find(t, result, PathPrefix+"../outside/tool.sqf")
	if climbing.Kind != KindExternal {
		t.Errorf("climbing path kind = %q, want external", climbing.Kind)
	}
	inside := find(t, result, PathPrefix+"overlays/inside.sqf")
	if inside.Kind != KindPath || !inside.Kind.Pinnable() {
		t.Errorf("project path = %#v, want a pinnable path", inside)
	}
}

// A relative path is read from its script's folder first, with the root-relative
// reading as the fallback, so a `../` declaration can name a file inside the project.
func TestScanAnchorsARelativePathToItsScript(t *testing.T) {
	root := t.TempDir()
	write(t, root, "steps1/run.sh", "#!/bin/bash\n#DEP: tool.sqf\n#DEP: ../overlays/shared.sqf\nrun\n")

	result := scan(t, root)
	tool := find(t, result, PathPrefix+"steps1/tool.sqf")
	if tool.Kind != KindPath || tool.Fallback != PathPrefix+"tool.sqf" {
		t.Errorf("tool = %#v, want the script-relative key with the root key as fallback", tool)
	}
	shared := find(t, result, PathPrefix+"overlays/shared.sqf")
	if shared.Kind != KindPath || shared.Fallback != "" {
		t.Errorf("shared = %#v, want a path inside the project with no fallback", shared)
	}
}

// Scripts in different folders that write the same text get one request each,
// so each pins its own file.
func TestScanKeepsSameTextFromDifferentFoldersApart(t *testing.T) {
	root := t.TempDir()
	write(t, root, "step1/run.sh", "#!/bin/bash\n#DEP: x.sqf\nrun\n")
	write(t, root, "step2/run.sh", "#!/bin/bash\n#DEP: x.sqf\nrun\n")

	result := scan(t, root)
	for _, key := range []string{PathPrefix + "step1/x.sqf", PathPrefix + "step2/x.sqf"} {
		request := find(t, result, key)
		if len(request.Scripts) != 1 {
			t.Errorf("%s scripts = %v, want its own script alone", key, request.Scripts)
		}
	}
}

// Two declarations that land on one file are one request.
func TestScanMergesDeclarationsThatNameOneFile(t *testing.T) {
	root := t.TempDir()
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: overlays/tool.sqf\nrun\n")
	write(t, root, "steps1/run.sh", "#!/bin/bash\n#DEP: ../overlays/tool.sqf\nrun\n")

	result := scan(t, root)
	tool := find(t, result, PathPrefix+"overlays/tool.sqf")
	if tool.Kind != KindPath || len(tool.Scripts) != 2 {
		t.Errorf("tool = %#v, want one path request from both scripts", tool)
	}
}

// A path that leaves the project from the script's folder and from the root stays external.
func TestScanKeepsAnEscapeExternalWhenItsScriptCannotRescueIt(t *testing.T) {
	root := t.TempDir()
	write(t, root, "steps1/run.sh", "#!/bin/bash\n#DEP: ../../outside/tool.sqf\nrun\n")

	result := scan(t, root)
	tool := find(t, result, PathPrefix+"../../outside/tool.sqf")
	if tool.Kind != KindExternal {
		t.Errorf("tool.Kind = %q, want external", tool.Kind)
	}
}

// An unpinnable declaration is always a finding, which is what makes `project
// validate` fail rather than pass while the project mounts something the lock
// cannot reproduce. Each names what closes it.
func TestScanFlagsEveryUnpinnableDeclaration(t *testing.T) {
	root := t.TempDir()
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: env.img\n#DEP: /shared/genome.sqf\nrun\n")

	result := scan(t, root)
	if len(result.Findings) != 2 {
		t.Fatalf("findings = %#v, want one per unpinnable declaration", result.Findings)
	}
	for _, finding := range result.Findings {
		if finding.Line == 0 {
			t.Errorf("finding has no line: %#v", finding)
		}
	}
	if !strings.Contains(result.Findings[0].Reason, "overlay freeze") {
		t.Errorf("the writable finding does not point at freeze: %q", result.Findings[0].Reason)
	}
	if !strings.Contains(result.Findings[1].Reason, "copy it under the project") {
		t.Errorf("the external finding does not say what to do: %q", result.Findings[1].Reason)
	}
}

// Repeating a declaration reports it once: the finding is about the dependency,
// not about each line that names it.
func TestScanReportsOneFindingPerUnpinnableDependency(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.sh", "#!/bin/bash\n#DEP: env.img\nrun\n")
	write(t, root, "b.sh", "#!/bin/bash\n#DEP: env.img\nrun\n")

	if findings := scan(t, root).Findings; len(findings) != 1 {
		t.Fatalf("findings = %#v, want one", findings)
	}
}

// A dot-directory carries tool state, not project source. A local conda env,
// .venv, .tox or .snakemake all ship shell scripts of their own, and a #DEP: in
// one of those would become a declaration this project has to pin.
func TestScanSkipsDotDirectories(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{".venv/bin", ".snakemake", ".git", "scripts"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o775); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, dep string) {
		t.Helper()
		body := "#!/usr/bin/env bash\n#DEP: " + dep + "\n"
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o664); err != nil {
			t.Fatal(err)
		}
	}
	write("scripts/a.sh", "real/1.0")
	write(".venv/bin/activate.sh", "phantom/9.9")
	write(".snakemake/x.sh", "phantom/9.9")
	write(".git/hook.sh", "phantom/9.9")

	result, err := Scan(root, ScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Requests) != 1 || result.Requests[0].Key != "real/1.0" {
		t.Fatalf("requests = %#v, want only real/1.0", result.Requests)
	}
}

// The root is the project, so it is read even when its own name is hidden.
func TestScanReadsAHiddenProjectRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".hidden-project")
	if err := os.MkdirAll(root, 0o775); err != nil {
		t.Fatal(err)
	}
	body := []byte("#!/usr/bin/env bash\n#DEP: real/1.0\n")
	if err := os.WriteFile(filepath.Join(root, "a.sh"), body, 0o664); err != nil {
		t.Fatal(err)
	}

	result, err := Scan(root, ScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Requests) != 1 {
		t.Fatalf("requests = %#v, want real/1.0", result.Requests)
	}
}

// A recipe's #DEP: are its artifact's build dependencies, already recorded in
// that artifact's provenance, not declarations the project mounts. $CNT_BUILD_PREFIX
// is what identifies one, and comments are stripped before the check.
func TestScanSkipsBuildRecipes(t *testing.T) {
	root := t.TempDir()
	write(t, root, "tool.sh", "#!/bin/bash\n#DEP: build-only/9.9\ninstall -d \"$CNT_BUILD_PREFIX/bin\"\n")
	write(t, root, "env.sh", "#!/bin/bash\n#DEP: build-only/8.8\ncp x \"${CNT_BUILD_PREFIX}\"/lib\n")
	write(t, root, "run.sh", "#!/bin/bash\n# built into $CNT_BUILD_PREFIX\n#DEP: real/1.0\n")

	result := scan(t, root)
	if got := keys(result); len(got) != 1 || got[0] != "real/1.0" {
		t.Fatalf("requests = %v, want real/1.0", got)
	}
	if len(result.Scripts) != 1 || result.Scripts[0] != "run.sh" {
		t.Errorf("scripts = %v, want run.sh alone", result.Scripts)
	}
}

// A run script's #DEP: takes min= and max= only, so optional is an unknown option and a finding.
func TestScanReportsAnOptionalDeclaration(t *testing.T) {
	root := t.TempDir()
	write(t, root, "svc.sh", "#!/bin/bash\n#DEP: cloudcli\n#DEP: opencode optional=true\nrun\n")

	result := scan(t, root)
	if got := keys(result); len(got) != 1 || got[0] != "cloudcli" {
		t.Fatalf("requests = %v, want only the plain line", got)
	}
	if len(result.Findings) != 1 || result.Findings[0].Line != 3 ||
		!strings.Contains(result.Findings[0].Reason, "unknown option optional=") {
		t.Errorf("findings = %+v, want line 3 refused as an unknown option", result.Findings)
	}
}

// A slot pins its default and every choice, open list or not, and a run mounts none of them unless a #DEP: names it.
func TestScanPinsSlotDefaultsAndChoices(t *testing.T) {
	root := t.TempDir()
	write(t, root, "quant.sh", "#!/bin/bash\n#DEP: salmon/1.10.0\n"+
		"#SLOT: genome default=grch38/genome/gencode/49 choices=grch38/genome/gencode/49,grcm39/genome/gencode/37\n"+
		"#SLOT: ann default=grch38/gtf/gencode/49 choices=grch38/gtf/gencode/49,grcm39/gtf/gencode/37,*\n"+
		"#SLOT: index\n"+
		"#SLOT: extra choices=x/y/1\n"+
		"quant\n")
	write(t, root, "other.sh", "#!/bin/bash\n#DEP: grcm39/genome/gencode/37\nrun\n")

	result := scan(t, root)
	want := []string{"grch38/genome/gencode/49", "grch38/gtf/gencode/49", "grcm39/genome/gencode/37", "grcm39/gtf/gencode/37", "salmon/1.10.0", "x/y/1"}
	if got := keys(result); !reflect.DeepEqual(got, want) {
		t.Fatalf("requests = %v, want %v (a slot with no default and no choices pins nothing)", got, want)
	}
	if !find(t, result, "grcm39/gtf/gencode/37").SlotOnly || !find(t, result, "x/y/1").SlotOnly {
		t.Error("a slot-only request should be marked")
	}
	if find(t, result, "grcm39/genome/gencode/37").SlotOnly {
		t.Error("a #DEP: elsewhere makes the request a mounted one")
	}
}

func TestScanReportsABadSlot(t *testing.T) {
	root := t.TempDir()
	write(t, root, "quant.sh", "#!/bin/bash\n#SLOT: genome default=a/b>1\nquant\n")
	result := scan(t, root)
	if len(result.Findings) != 1 || !strings.Contains(result.Findings[0].Reason, "'>' is not allowed") {
		t.Fatalf("findings = %+v", result.Findings)
	}
}

// optional=true is for helpers. A script that carries it in a slot is a finding, and its other slots still pin.
func TestScanReportsAnOptionalSlot(t *testing.T) {
	root := t.TempDir()
	write(t, root, "svc.sh", "#!/bin/bash\n#SLOT: genome default=a/g/1\n#SLOT: extra optional=true\nrun\n")
	result := scan(t, root)
	if len(result.Findings) != 1 || !strings.Contains(result.Findings[0].Reason, "unknown option optional=") {
		t.Fatalf("findings = %+v", result.Findings)
	}
	if got := keys(result); !reflect.DeepEqual(got, []string{"a/g/1"}) {
		t.Errorf("requests = %v, want the other slot's default still pinned", got)
	}
}

// A declaration takes a range, kept in its key, and a range that admits nothing is refused.
func TestParseDeclarationTakesARange(t *testing.T) {
	request, reason := ParseDeclaration("samtools/1 min=1.10 max=1.25")
	if reason != "" || request.Key != "samtools/1 min=1.10 max=1.25" || request.Dep.Max != "1.25" {
		t.Errorf("request = %+v, reason = %q", request, reason)
	}
	if _, reason := ParseDeclaration("samtools/1.22 min=1.10"); !strings.Contains(reason, "outside samtools/1.22") {
		t.Errorf("a range outside the family: reason = %q", reason)
	}
}

// Lines that differ only in type= share a pin, which cannot be of two types.
func TestScanMergesTypes(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.sh", "#!/bin/bash\n#DEP: r/4.4.3\n")
	write(t, root, "b.sh", "#!/bin/bash\n#SLOT: r type=os default=r/4.4.3\n")
	result := scan(t, root)
	if got := find(t, result, "r/4.4.3"); got.Declaration() != "r/4.4.3 type=os" || len(result.Requests) != 1 || len(result.Findings) != 0 {
		t.Errorf("request = %+v, findings = %v", got, result.Findings)
	}

	write(t, root, "c.sh", "#!/bin/bash\n#DEP: r/4.4.3 type=app\n")
	result = scan(t, root)
	if len(result.Findings) != 1 || !strings.Contains(result.Findings[0].Reason, "one pin answers both") {
		t.Errorf("findings = %v", result.Findings)
	}
}

// A file that cannot be read may be a script. It is reported, no pin is called stale over it, and an ignore line covers it.
func TestAFileThatCannotBeReadIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	root := projectRoot(t)
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: star/2.7.11b\n")
	if err := os.Chmod(filepath.Join(root, "run.sh"), 0); err != nil {
		t.Fatal(err)
	}
	l := New()
	l.Pins["star/2.7.11b"] = pinOf("provenance/star--2.7.11b@aaaaaaaaaaaa")

	result := scan(t, root)
	unread := result.Unread()
	if len(unread) != 1 || unread[0].Script != "run.sh" || unread[0].Reason != "cannot be read: permission denied" {
		t.Fatalf("unread = %+v", unread)
	}
	if stale := StalePins(l, result); len(stale) != 0 {
		t.Errorf("stale = %v, want none", stale)
	}
	if got, err := ScriptsMatching(root, "/run.sh"); err != nil || len(got) != 1 {
		t.Errorf("ScriptsMatching = %v, %v, want the file", got, err)
	}
}

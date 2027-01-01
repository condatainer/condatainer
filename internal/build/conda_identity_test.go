package build

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/conda"
)

// condaFileBuild is a build of a Conda file that holds text, with an empty workspace.
func condaFileBuild(t *testing.T, name, text string) *BuildObject {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, name)
	writeTestFile(t, file, text)
	b, err := NewCondaObjectWithSource("x", file, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	b.ws.Root, b.ws.CntDir, b.ws.TmpDir = root, filepath.Join(root, "cnt"), filepath.Join(root, "tmp")
	return b
}

func writeTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

var solvedPython = conda.Package{
	Name: "python", Version: "3.12.5", Build: "h2_0", Channel: "conda-forge", Subdir: "linux-64",
	URL: "https://conda.anaconda.org/conda-forge/linux-64/python-3.12.5-h2_0.conda", SHA256: strings.Repeat("ab", 32),
}

// installedPython puts solvedPython into the payload, and what pip wrote when it installed cowsay from link.
func installedPython(t *testing.T, b *BuildObject, link string) {
	t.Helper()
	prefix := filepath.Join(b.ws.CntDir, "x")
	record, err := json.Marshal(solvedPython)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(prefix, "conda-meta", "python-3.12.5-h2_0.json"), string(record))
	if link == "" {
		return
	}
	writeTestFile(t, filepath.Join(prefix, "lib/python3.12/site-packages/cowsay-6.1.dist-info/METADATA"), "Name: cowsay\nVersion: 6.1\n")
	writeTestFile(t, filepath.Join(b.ws.TmpDir, pipReportName),
		`{"install":[{"download_info":{"url":"`+link+`","archive_info":{"hashes":{"sha256":"`+strings.Repeat("cd", 32)+`"}}},"metadata":{"name":"cowsay","version":"6.1"}}]}`)
}

func TestThePredictedIdentityIsTheRecordedOne(t *testing.T) {
	b := condaFileBuild(t, "env.yml", "dependencies:\n  - python\n")
	predicted, err := b.solvedIdentity([]conda.Package{solvedPython})
	if err != nil {
		t.Fatal(err)
	}
	installedPython(t, b, "")
	b.captureCondaExports(context.Background())
	b.keysFromSources(context.Background())
	if b.keys.Identity != predicted || predicted.Empty() {
		t.Errorf("recorded %+v, predicted %+v", b.keys.Identity, predicted)
	}
}

// What the solve does not say cannot be predicted: the packages of pip, and a package without its SHA-256.
func TestNoPredictionForWhatTheSolveLeavesOut(t *testing.T) {
	for name, text := range map[string]string{
		"env.yml":  "dependencies:\n  - python\n  - pip:\n    - cowsay\n",
		"list.txt": "@CONDATAINER-EXPLICIT\n" + solvedPython.URL + "\npip cowsay==6.1\n",
	} {
		b := condaFileBuild(t, name, text)
		if _, err := b.PredictIdentity(context.Background()); !errors.Is(err, ErrNoPrediction) || !strings.Contains(err.Error(), "pip") {
			t.Errorf("%s: error = %v, want no prediction because of pip", name, err)
		}
	}
	bare := solvedPython
	bare.SHA256 = ""
	if _, err := condaFileBuild(t, "env.yml", "").solvedIdentity([]conda.Package{solvedPython, bare}); !errors.Is(err, ErrNoPrediction) {
		t.Errorf("a package without a SHA-256: error = %v, want no prediction", err)
	}
}

func TestCondaBuildRecordsThePipPackages(t *testing.T) {
	record := func(link string) (meta.Keys, string) {
		b := condaFileBuild(t, "env.yml", "")
		installedPython(t, b, link)
		b.captureCondaExports(context.Background())
		b.keysFromSources(context.Background())
		return b.keys, string(b.keySources()[conda.ExplicitFileName])
	}
	none, _ := record("")
	keys, explicit := record("https://files.pythonhosted.org/cowsay-6.1.whl")
	if want := "pip cowsay @ https://files.pythonhosted.org/cowsay-6.1.whl#sha256=" + strings.Repeat("cd", 32) + "\n"; !strings.HasSuffix(explicit, want) {
		t.Errorf("explicit.txt = %q, want the line %q", explicit, want)
	}
	if keys.Identity == none.Identity || keys.Equiv == none.Equiv {
		t.Error("a pip package left a key as it was")
	}
	// A wheel of this machine cannot be found on another one, so nothing is claimed about the overlay.
	if keys, explicit := record("file:///home/me/cowsay-6.1.whl"); explicit != "" || !keys.Identity.Empty() {
		t.Errorf("a local wheel was recorded: %q %+v", explicit, keys)
	}
}

// Micromamba gets the Conda packages of a list, and pip the others.
func TestABuildFromAListInstallsItsPipPackages(t *testing.T) {
	withProvisionedLibexec(t)
	b := condaFileBuild(t, "list.txt", "@CONDATAINER-EXPLICIT\n"+solvedPython.URL+"\npip cowsay==6.1\n")
	if err := os.MkdirAll(b.ws.TmpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	opts, err := b.condaInstallExecOpts()
	if err != nil {
		t.Fatal(err)
	}
	script := opts.Command[len(opts.Command)-1]
	create, pip := strings.Index(script, " create "), strings.Index(script, " pip ")
	if create < 0 || pip < create {
		t.Errorf("pip should run after Micromamba:\n%s", script)
	}
	if got, err := os.ReadFile(filepath.Join(b.ws.TmpDir, condaListName)); err != nil || string(got) != "@EXPLICIT\n"+solvedPython.URL+"\n" || !strings.Contains(script, condaListName) {
		t.Errorf("the list for Micromamba = %q (%v)", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(b.ws.TmpDir, pipListName)); err != nil || string(got) != "cowsay==6.1\n" {
		t.Errorf("the list for pip = %q (%v)", got, err)
	}
}

func TestACondaFileWithALocalPipPackageIsRefused(t *testing.T) {
	file := filepath.Join(t.TempDir(), "env.yml")
	writeTestFile(t, file, "dependencies:\n  - pip\n  - pip:\n    - -r requirements.txt\n")
	if _, err := NewCondaObjectWithSource("x", file, t.TempDir(), false); !errors.Is(err, conda.ErrPipLocal) {
		t.Errorf("error = %v, want ErrPipLocal", err)
	}
}

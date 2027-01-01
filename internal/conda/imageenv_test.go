package conda

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// packImg makes an ext3 image whose upper/ holds the files of dir.
func packImg(t *testing.T, dir string) string {
	t.Helper()
	for _, bin := range []string{"mke2fs", "debugfs"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not available", bin)
		}
	}
	root := t.TempDir()
	if err := os.Rename(dir, filepath.Join(root, "upper")); err != nil {
		t.Fatal(err)
	}
	img := filepath.Join(t.TempDir(), "env.img")
	if out, err := exec.Command("mke2fs", "-q", "-t", "ext3", "-d", root, img, "8M").CombinedOutput(); err != nil {
		t.Fatalf("mke2fs: %v\n%s", err, out)
	}
	return img
}

// writeEnvironment puts an environment with Python, the given Conda packages and pip packages, each name=version, under dir.
func writeEnvironment(t *testing.T, dir string, conda, pip []string) {
	t.Helper()
	for _, spec := range conda {
		name, version, _ := strings.Cut(spec, "=")
		writeFile(t, filepath.Join(dir, "conda-meta", name+"-"+version+"-0.json"),
			`{"name":"`+name+`","version":"`+version+`","build_string":"0","channel":"conda-forge","url":"`+forge+name+`.conda","files":[]}`)
	}
	for _, spec := range pip {
		name, version, _ := strings.Cut(spec, "=")
		writeFile(t, filepath.Join(dir, site, name+"-"+version+".dist-info", "METADATA"), "Name: "+name+"\nVersion: "+version+"\n")
	}
}

// names lists the packages of env, those of pip after a +.
func names(env *EnvironmentRecord) string {
	var out []string
	for _, p := range env.Packages {
		out = append(out, p.Name)
	}
	for _, p := range env.Pip {
		out = append(out, "+"+p.Requirement())
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestReadImageEnvironmentJoinsAnImageWithItsSnapshot(t *testing.T) {
	requireSquashfsTools(t)
	base := t.TempDir()
	writeEnvironment(t, filepath.Join(base, "cnt_env"), []string{"python=3.12.5", "xz=5.8", "zlib=1.3"}, []string{"cowsay=6.1", "six=1.16"})
	writeFile(t, filepath.Join(base, "cnt_env/.condarc"), "channels:\n  - bioconda\n")
	writeFile(t, filepath.Join(base, "cnt_env/conda-meta/history"), "# update specs: [\"python\", \"xz\"]\n")
	snapshot := filepath.Join(t.TempDir(), "env.sqf")
	packSqf(t, base, snapshot)

	top := filepath.Join(t.TempDir(), "top")
	writeEnvironment(t, filepath.Join(top, "cnt_env"), []string{"jq=1.8"}, []string{"cowsay=6.0"})
	writeFile(t, filepath.Join(top, "cnt_env/conda-meta/.wh.xz-5.8-0.json"), "")
	writeFile(t, filepath.Join(top, "cnt_env", site, ".wh.six-1.16.dist-info"), "")
	writeFile(t, filepath.Join(top, "cnt_env", site, ".wh.cowsay-6.1.dist-info"), "")
	img := packImg(t, top)

	for _, tc := range []struct {
		layers []string
		want   string
	}{
		{[]string{snapshot}, "+cowsay==6.1 +six==1.16 python xz zlib"},
		{[]string{snapshot, img}, "+cowsay==6.0 jq python zlib"},
	} {
		env, err := ReadImageEnvironment(t.Context(), "/cnt_env", tc.layers...)
		if err != nil {
			t.Fatal(err)
		}
		if got := names(env); got != tc.want {
			t.Errorf("%d layers: packages = %q, want %q", len(tc.layers), got, tc.want)
		}
		if !slices.Equal(env.Priority, []string{"conda-forge", "bioconda"}) || !slices.Equal(env.Specs, []string{"python", "xz"}) {
			t.Errorf("channels = %q, specs = %q", env.Priority, env.Specs)
		}
	}
	if _, err := ReadImageEnvironment(t.Context(), "/cnt/other", snapshot); !errors.Is(err, ErrNoCondaMeta) {
		t.Errorf("error = %v, want ErrNoCondaMeta", err)
	}
}

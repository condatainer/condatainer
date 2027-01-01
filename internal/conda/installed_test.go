package conda

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const site = "lib/python3.12/site-packages/"

// pipEnv is an environment whose Python has one Conda package, wheel, and the given files more.
func pipEnv(files map[string]string) fstest.MapFS {
	env := fstest.MapFS{
		"conda-meta/history":                     {Data: []byte("# update specs: [\"python\"]\n")},
		"conda-meta/python-3.12.5-h2_0.json":     {Data: []byte(`{"name":"python","version":"3.12.5","build_string":"h2_0","url":"u","channel":"conda-forge","subdir":"linux-64","sha256":"` + sumA + `","files":["bin/python"]}`)},
		"conda-meta/wheel-0.48.0-0.json":         {Data: []byte(`{"name":"wheel","version":"0.48.0","files":["` + site + `wheel-0.48.0.dist-info/METADATA"]}`)},
		site + "wheel-0.48.0.dist-info/METADATA": {Data: []byte("Name: wheel\nVersion: 0.48.0\n")},
	}
	for name, text := range files {
		env[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return env
}

func TestReadInstalled(t *testing.T) {
	env := pipEnv(map[string]string{
		site + "Cow_Say-6.1.dist-info/METADATA":             "Metadata-Version: 2.1\nName: Cow_Say\nVersion: 6.1\n\nName: in the text\n",
		site + "labtool-1.0.dist-info/METADATA":             "Name: labtool\nVersion: 1.0\n",
		site + "labtool-1.0.dist-info/direct_url.json":      `{"url":"https://me:secret@github.com/lab/labtool?x=token","vcs_info":{"vcs":"git","commit_id":"abc123"},"subdirectory":"py"}`,
		site + "linked-1.0.dist-info/METADATA":              "Name: linked\nVersion: 1.0\n",
		site + "linked-1.0.dist-info/direct_url.json":       `{"url":"https://lab.org/linked.whl","archive_info":{"hash":"sha256=` + sumB + `"}}`,
		site + "mine-1.0.dist-info/METADATA":                "Name: mine\nVersion: 1.0\n",
		site + "mine-1.0.dist-info/direct_url.json":         `{"url":"file:///home/me/mine","dir_info":{"editable":true}}`,
		site + "old-1.0-py3.12.egg-info":                    "Name: old\nVersion: 1.0\n",
		site + "older-1.0-py3.12.egg-info/PKG-INFO":         "Name: older\nVersion: 1.0\n",
		site + "~owsay-6.0.dist-info/METADATA":              "Name: cowsay\nVersion: 6.0\n",
		"lib/python3.11/site-packages/x.dist-info/METADATA": "Name: of-another-python\nVersion: 1.0\n",
	})
	in, err := ReadInstalled(env, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Packages) != 2 || in.Packages[0].Build != "h2_0" || in.Packages[0].SHA256 != sumA {
		t.Errorf("Conda packages = %+v", in.Packages)
	}
	var got []string
	for _, p := range in.Pip {
		got = append(got, p.Requirement())
	}
	want := []string{
		"cow-say==6.1",
		"labtool @ git+https://github.com/lab/labtool@abc123#subdirectory=py",
		"linked @ https://lab.org/linked.whl#sha256=" + sumB,
		"mine==1.0", "old==1.0", "older==1.0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("pip packages = %q, want %q", got, want)
	}
	if local := in.LocalPip(); !slices.Equal(local, []string{"mine"}) {
		t.Errorf("local packages = %q, want mine", local)
	}
}

// The report gives the exact file. It also has a package that replaced the same version from Conda, whose record looks like Conda's.
func TestReadInstalledWithTheReportOfPip(t *testing.T) {
	entry := func(name, version, url string) string {
		return `{"download_info":{"url":"` + url + `","archive_info":{"hashes":{"sha256":"` + sumB + `"}}},"metadata":{"name":"` + name + `","version":"` + version + `"}}`
	}
	report := `{"install":[` + strings.Join([]string{
		entry("Cowsay", "6.1", "https://files.pythonhosted.org/cowsay.whl"),
		entry("wheel", "0.48.0", "https://lab.org/wheel.whl"),
		entry("stale", "1.0", "https://lab.org/stale-1.whl"),
	}, ",") + `]}`
	in, err := ReadInstalled(pipEnv(map[string]string{
		site + "cowsay-6.1.dist-info/METADATA": "Name: cowsay\nVersion: 6.1\n",
		site + "stale-2.0.dist-info/METADATA":  "Name: stale\nVersion: 2.0\n",
	}), []byte(report))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range in.Pip {
		got = append(got, p.Requirement())
	}
	want := []string{"cowsay @ https://files.pythonhosted.org/cowsay.whl#sha256=" + sumB, "stale==2.0", "wheel @ https://lab.org/wheel.whl#sha256=" + sumB}
	if !slices.Equal(got, want) {
		t.Errorf("pip packages = %q, want %q", got, want)
	}
}

func TestWithoutLogin(t *testing.T) {
	for in, want := range map[string]string{
		"https://me:secret@lab.org/a.whl?sig=x":       "https://lab.org/a.whl",
		"https://token@lab.org":                       "https://lab.org",
		"ssh://git@github.com/lab/tool.git":           "ssh://git@github.com/lab/tool.git",
		"ssh://git:secret@github.com/lab/tool":        "ssh://git@github.com/lab/tool",
		"https://conda.lab.org/t/to-ken/lab/noarch/a": "https://conda.lab.org/lab/noarch/a",
		"https://lab.org/a@1/b.whl":                   "https://lab.org/a@1/b.whl",
	} {
		if got := withoutLogin(in); got != want {
			t.Errorf("withoutLogin(%q) = %q, want %q", in, got, want)
		}
	}
	if got := WithoutLogins([]string{"conda-forge", "https://x.org/t/abc/lab"}); !slices.Equal(got, []string{"conda-forge", "https://x.org/lab"}) {
		t.Errorf("channels = %q", got)
	}
}

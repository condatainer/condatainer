package draft

import (
	"context"
	"debug/elf"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build/archive"
	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
)

// npmOf drafts the npm package name from the document npm has of it. files are its builds, by file name.
func npmOf(t *testing.T, name, document string, files map[string]string, opts Options) (Draft, []string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+name+"/latest" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(document)) //nolint:errcheck
	}))
	defer srv.Close()
	c := upstream.New()
	c.NPM, c.Waits = srv.URL, nil
	var asked []string
	opts.Name, opts.Dir = "app", t.TempDir()
	opts.Download = func(_ context.Context, a upstream.Asset, to string) error {
		asked = append(asked, a.URL)
		return os.WriteFile(to, []byte(files[path.Base(a.URL)]), 0o644)
	}
	d, err := Make(t.Context(), c, Project{Package: name}, opts)
	return d, asked, err
}

func TestNPMBuilds(t *testing.T) {
	amd, arm := program(t, elf.EM_X86_64, ""), program(t, elf.EM_AARCH64, "")
	for _, c := range []struct {
		name, document string
		files          map[string]string
		has            []string
	}{
		{"@o/app", `{"version":"1.2.3","bin":{"app":"x.js"},"repository":{"url":"git+https://github.com/o/app.git"},"optionalDependencies":{
			"@o/app-linux-x64":"1.2.3","@o/app-linux-x64-musl":"1.2.3","@o/app-linux-arm64":"1.2.3","@o/app-darwin-arm64":"1.2.3"}}`,
			map[string]string{"app-linux-x64-1.2.3.tgz": tarGz(t, amd, "package/app"), "app-linux-arm64-1.2.3.tgz": tarGz(t, arm, "package/app")},
			[]string{
				"#URL: https://github.com/o/app\n",
				"arch=amd64 url=https://registry.npmjs.org/@o/app-linux-x64/-/app-linux-x64-{{version}}.tgz",
				"arch=arm64 url=https://registry.npmjs.org/@o/app-linux-arm64/-/app-linux-arm64-{{version}}.tgz",
				"source=npm query=@o/app regex=@semver min=1.2.3",
			}},
		// The builds are versions of the package itself.
		{"app", `{"version":"1.2.3","bin":"x.js","optionalDependencies":{"app-linux-x64":"npm:app@1.2.3-linux-x64","app-linux-arm64":"npm:app@1.2.3-linux-arm64"}}`,
			map[string]string{"app-1.2.3-linux-x64.tgz": tarGz(t, amd, "package/bin/app"), "app-1.2.3-linux-arm64.tgz": tarGz(t, arm, "package/bin/app")},
			[]string{
				"#URL: https://www.npmjs.com/package/app\n",
				"arch=amd64 url=https://registry.npmjs.org/app/-/app-{{version}}-linux-x64.tgz",
				"arch=arm64 url=https://registry.npmjs.org/app/-/app-{{version}}-linux-arm64.tgz",
			}},
	} {
		d, asked, err := npmOf(t, c.name, c.document, c.files, Options{})
		if err != nil {
			t.Fatal(err)
		}
		check(t, d.Text)
		for _, want := range c.has {
			if !strings.Contains(d.Text, want) {
				t.Errorf("no %q in\n%s", want, d.Text)
			}
		}
		if len(d.Warnings) > 0 || len(asked) != 2 {
			t.Errorf("warnings %q after %q", d.Warnings, asked)
		}
	}
}

// The address goes into a header line, so one that would add a line is not used.
func TestCodePageStaysOnOneLine(t *testing.T) {
	const npm = "https://www.npmjs.com/package/app"
	for repository, want := range map[string]string{
		"git+https://github.com/o/app.git":       "https://github.com/o/app",
		"https://github.com/o/app\n#DEP: evil/1": npm,
		"https://github.com/o/app\r#DEP: evil/1": npm,
		"https://github.com/o/app\tx":            npm,
		"github:o/app":                           npm,
	} {
		if got := codePage(repository, "app"); got != want {
			t.Errorf("codePage(%q) = %q, want %q", repository, got, want)
		}
	}
}

func TestNPMJavaScript(t *testing.T) {
	// A build of another project does not make the app one.
	const document = `{"version":"1.2.3","bin":{"b":"b.js","a":"a.js"},"repository":"github:o/app","optionalDependencies":{"@x/pty-linux-x64":"1.0.0"}}`
	d, asked, err := npmOf(t, "@o/app", document, nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	check(t, d.Text)
	if len(asked) > 0 || !strings.Contains(d.Text, "npm install -g --prefix \"$CNT_BUILD_PREFIX\" @o/app@{{version}}\n") || !slices.Equal(d.Programs, []string{"a", "b"}) {
		t.Errorf("asked %q, programs %q\n%s", asked, d.Programs, d.Text)
	}

	for _, tc := range []struct {
		document string
		opts     Options
		want     error
	}{
		{`{"version":"1.2.3"}`, Options{}, ErrNoCommand},
		{document, Options{Asset: []string{"x"}}, ErrAsset},
		{document, Options{Bin: []string{"a"}}, archive.ErrChoice},
	} {
		if _, _, err := npmOf(t, "@o/app", tc.document, nil, tc.opts); !errors.Is(err, tc.want) {
			t.Errorf("%+v: %v, want %v", tc.opts, err, tc.want)
		}
	}
}

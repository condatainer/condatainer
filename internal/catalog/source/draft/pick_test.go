package draft

import (
	"errors"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
)

func assetsOf(names string) []upstream.Asset {
	var out []upstream.Asset
	for _, name := range strings.Fields(names) {
		out = append(out, upstream.Asset{Name: name})
	}
	return out
}

func namesOf(files []candidate) string {
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.Name
	}
	return strings.Join(names, " ")
}

func TestChoose(t *testing.T) {
	const zellij = `zellij-x86_64-unknown-linux-gnu.tar.gz zellij-x86_64-unknown-linux-musl.tar.gz zellij-x86_64-unknown-linux-musl.sha256sum
		zellij-no-web-x86_64-unknown-linux-musl.tar.gz zellij-aarch64-unknown-linux-musl.tar.gz zellij-no-web-aarch64-unknown-linux-musl.tar.gz`
	for _, c := range []struct {
		name, assets string
		asset        []string
		first        string
		partners     string
		err          error
	}{
		{"a pair with other systems and checksums",
			"rg-1.0-x86_64-unknown-linux-musl.tar.gz rg-1.0-x86_64-unknown-linux-musl.tar.gz.sha256 rg-1.0-aarch64-unknown-linux-gnu.tar.gz rg-1.0-aarch64-apple-darwin.tar.gz rg-1.0-x86_64-pc-windows-msvc.zip rg_1.0_amd64.deb rg-1.0-i686-unknown-linux-gnu.tar.gz",
			nil, "rg-1.0-x86_64-unknown-linux-musl.tar.gz", "rg-1.0-aarch64-unknown-linux-gnu.tar.gz", nil},
		{"musl first, and the pair of what is taken first",
			"uv-x86_64-unknown-linux-gnu.tar.gz uv-x86_64-unknown-linux-musl.tar.gz uv-aarch64-unknown-linux-gnu.tar.gz uv-aarch64-unknown-linux-musl.tar.gz",
			nil, "uv-x86_64-unknown-linux-musl.tar.gz uv-x86_64-unknown-linux-gnu.tar.gz", "uv-aarch64-unknown-linux-musl.tar.gz uv-aarch64-unknown-linux-gnu.tar.gz", nil},
		{"a build for an old CPU last", "app-linux-x64-baseline-musl.tar.gz app-linux-x64-baseline.tar.gz app-linux-x64.tar.gz app-linux-arm64.tar.gz",
			nil, "app-linux-x64.tar.gz app-linux-x64-baseline-musl.tar.gz app-linux-x64-baseline.tar.gz", "app-linux-arm64.tar.gz", nil},
		{"two words for one CPU", "nvim-linux-x86_64.tar.gz nvim-linux-x86_64.appimage nvim-linux-arm64.tar.gz",
			nil, "nvim-linux-x86_64.tar.gz", "nvim-linux-arm64.tar.gz", nil},
		{"a bare program before its archives", "yq_linux_amd64.tar.gz yq_linux_amd64 yq_linux_amd64.tar.xz yq_linux_arm64 yq_linux_arm yq_darwin_amd64",
			nil, "yq_linux_amd64 yq_linux_amd64.tar.gz yq_linux_amd64.tar.xz", "yq_linux_arm64", nil},
		{"a version at the end", "app.linux-amd64-1.2.3 app.linux-arm64-1.2.3 app.amd64", nil, "app.linux-amd64-1.2.3", "app.linux-arm64-1.2.3", nil},
		{"no CPU in any name", "rpvg-v1.0_linux.tar.gz rpvg-v1.0.tar.gz", nil, "rpvg-v1.0_linux.tar.gz", "", nil},
		{"a weak CPU word beside a strong one", "app-linux64.tar.gz app-linux-arm64.tar.gz", nil, "app-linux-arm64.tar.gz", "", nil},
		{"arm64 only", "app-linux-arm64.tar.gz", nil, "app-linux-arm64.tar.gz", "", nil},
		{"several programs", zellij, nil, "", "", ErrManyPrograms},
		{"one asset", zellij, []string{"zellij-x86_64-unknown-linux-musl.tar.gz"}, "zellij-x86_64-unknown-linux-musl.tar.gz", "zellij-aarch64-unknown-linux-musl.tar.gz", nil},
		{"an asset for each CPU", "a-arm64.tar.gz b-x64.tar.gz c-x64.tar.gz", []string{"a-arm64.tar.gz", "b-x64.tar.gz"}, "b-x64.tar.gz", "a-arm64.tar.gz", nil},
		{"two assets for one CPU", "a-x64.tar.gz b-x64.tar.gz", []string{"a-x64.tar.gz", "b-x64.tar.gz"}, "", "", ErrAsset},
		{"an asset that is not there", "a-x64.tar.gz", []string{"b"}, "", "", ErrAsset},
		{"nothing for Linux", "app-darwin-arm64.tar.gz app-1.2.tar.bz2 app-linux-x64.zip", nil, "", "", ErrNoFile},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := choose(assetsOf(c.assets), c.asset, true)
			if !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if err != nil {
				if strings.Contains(err.Error(), "sha256") {
					t.Errorf("a checksum is listed: %v", err)
				}
				return
			}
			if names := namesOf(got.first); names != c.first {
				t.Errorf("first = %s\nwant    %s", names, c.first)
			}
			if names := namesOf(got.partners(got.first[0])); names != c.partners {
				t.Errorf("partners = %s\nwant       %s", names, c.partners)
			}
		})
	}
}

func TestVersionOfATag(t *testing.T) {
	for tag, want := range map[string][2]string{
		"v4.151.0":      {"4.151.0", "@semver"},
		"14.1.0":        {"14.1.0", "@semver"},
		"v1.22":         {"1.22", "@version"},
		"v61":           {"61", "@int"},
		"jq-1.8.2":      {"1.8.2", `^jq-(\d+(?:\.\d+)+[a-z]?\d*)$`},
		"rust-v0.180.0": {"0.180.0", `^rust-v(\d+(?:\.\d+)+[a-z]?\d*)$`},
		"2.7.11b":       {"2.7.11b", `^(\d+(?:\.\d+)+[a-z]?\d*)$`},
		"b6123":         {"6123", `^b(\d+)$`},
	} {
		if version, regex, err := versionOf(tag); err != nil || [2]string{version, regex} != want {
			t.Errorf("versionOf(%q) = %q, %q, %v; want %q", tag, version, regex, err, want)
		}
	}
	if _, _, err := versionOf("nightly"); !errors.Is(err, ErrVersion) {
		t.Errorf("versionOf(nightly): %v", err)
	}
}

func TestTemplated(t *testing.T) {
	for text, want := range map[string]string{
		"https://x/v1.2/app-1.2-linux.tar.gz": "https://x/v{{version}}/app-{{version}}-linux.tar.gz",
		"https://x/v1.2/app-11.2-1.2.5.zip":   "https://x/v{{version}}/app-11.2-1.2.5.zip",
		"https://x/app.1.2.tar.gz":            "https://x/app.{{version}}.tar.gz",
		"https://x/app-1.2":                   "https://x/app-{{version}}",
	} {
		if got := templated(text, "1.2"); got != want {
			t.Errorf("templated(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestParseProject(t *testing.T) {
	for arg, want := range map[string]string{
		"https://github.com/BurntSushi/ripgrep":                                "github.com/BurntSushi/ripgrep",
		"https://github.com/BurntSushi/ripgrep.git":                            "github.com/BurntSushi/ripgrep",
		"https://codeberg.org/a/b/releases":                                    "codeberg.org/a/b",
		"https://gitea.com/a/b/releases":                                       "gitea.com/a/b",
		"https://gitlab.com/a/b.git":                                           "gitlab.com/a/b",
		"https://gitlab.com/a/b/c/-/releases/v1":                               "gitlab.com/a/b/c",
		"npm:esbuild":                                                          "esbuild",
		"npm:@openai/codex":                                                    "@openai/codex",
		"https://www.npmjs.com/package/@openai/codex/v/0.1.0":                  "@openai/codex",
		"https://registry.npmjs.org/@openai/codex/-/codex-0.1.0.tgz":           "@openai/codex",
		"https://registry.npmjs.org/esbuild/-/esbuild-0.1.0.tgz":               "esbuild",
		"https://www.github.com/a/b/releases/download/v1/b-linux-amd64.tar.gz": "github.com/a/b",
	} {
		if p, err := ParseProject(arg); err != nil || strings.TrimPrefix(p.Host+"/"+p.Repo+p.Package, "/") != want {
			t.Errorf("ParseProject(%q) = %v, %v", arg, p, err)
		}
	}
	for _, arg := range []string{"github.com/a/b", "https://github.com/a", "https://gitlab.com/a/-/b", "https://example.org/a/b.tar.gz", "a/b", "", "npm:", "npm:a/b", "npm:x@1.2", "https://www.npmjs.com/~me", "https://www.npmjs.com/package", "https://registry.npmjs.org"} {
		if _, err := ParseProject(arg); !errors.Is(err, ErrProject) {
			t.Errorf("ParseProject(%q): %v", arg, err)
		}
	}
	if name := (Project{Repo: "alexdobin/STAR"}).Name(); name != "star" {
		t.Errorf("Name = %q", name)
	}
}

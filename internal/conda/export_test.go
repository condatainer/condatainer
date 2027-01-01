package conda

import (
	"slices"
	"strings"
	"testing"
)

const (
	sumA   = "1dd3fffd892081df9726d7eb7e0dea6198962ba775bd88842135a4ddb4deb3c9"
	sumB   = "1a0d382c515ebf55f8ee1f38c8b81bc95af5c2acc42ad53b66bc5df932032f96"
	forge  = "https://conda.anaconda.org/conda-forge/linux-64/"
	cowsay = "https://files.pythonhosted.org/packages/f1/13/63c0/cowsay-6.1-py3-none-any.whl#sha256=" + sumA
)

// cowEnv has two Conda packages and two from pip, in no order.
func cowEnv() Installed {
	return Installed{
		Packages: []Package{
			{Name: "python", Version: "3.12.5", Build: "h2ad013b_0", URL: forge + "python-3.12.5-h2ad013b_0.conda", Channel: "conda-forge", Subdir: "linux-64", SHA256: sumB},
			{Name: "star", Version: "2.7", Build: "0", URL: "https://conda.anaconda.org/bioconda/noarch/star-2.7-0.tar.bz2", Channel: "bioconda", Subdir: "noarch"},
		},
		Pip: []PipPackage{
			{Name: "labtool", Version: "1.0", Link: "git+https://github.com/lab/labtool@abc123"},
			{Name: "cowsay", Version: "6.1", Link: cowsay},
		},
	}
}

func lines(parts ...string) string { return strings.Join(parts, "\n") + "\n" }

func TestExplicit(t *testing.T) {
	got, err := cowEnv().Explicit()
	if err != nil {
		t.Fatal(err)
	}
	want := lines("@CONDATAINER-EXPLICIT",
		"https://conda.anaconda.org/bioconda/noarch/star-2.7-0.tar.bz2",
		forge+"python-3.12.5-h2ad013b_0.conda#"+sumB,
		"pip cowsay @ "+cowsay,
		"pip labtool @ git+https://github.com/lab/labtool@abc123")
	if string(got) != want {
		t.Errorf("explicit:\n%s\nwant:\n%s", got, want)
	}
	if want := []string{"cowsay @ " + cowsay, "labtool @ git+https://github.com/lab/labtool@abc123"}; !slices.Equal(PipRequirements(got), want) {
		t.Errorf("requirements = %q, want %q", PipRequirements(got), want)
	}
}

// Two environments that differ in one pip package have two lists, and two commits of one version also differ in what can replace what.
func TestAPipPackageChangesTheLists(t *testing.T) {
	both := func(change func(*Installed)) (string, string) {
		in := cowEnv()
		change(&in)
		explicit, err := in.Explicit()
		if err != nil {
			t.Fatal(err)
		}
		environment, err := in.Environment(nil, EnvironmentOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return string(explicit), string(environment)
	}
	explicit, environment := both(func(*Installed) {})
	for name, change := range map[string]func(*Installed){
		"commit": func(in *Installed) { in.Pip[0].Link = "git+https://github.com/lab/labtool@def456" },
		"version": func(in *Installed) {
			in.Pip[1].Version, in.Pip[1].Link = "6.0", strings.Replace(cowsay, "6.1", "6.0", 1)
		},
	} {
		if e, y := both(change); e == explicit || y == environment {
			t.Errorf("another %s left a list as it was:\n%s\n%s", name, e, y)
		}
	}
}

func TestExplicitRefusesAPackageWithoutAURL(t *testing.T) {
	_, err := Installed{Packages: []Package{{Name: "mystery", Version: "1.0"}}}.Explicit()
	if err == nil || !strings.Contains(err.Error(), "mystery") {
		t.Fatalf("error = %v, want one naming the package", err)
	}
}

func TestEnvironment(t *testing.T) {
	priority := []string{"conda-forge", "https://conda.anaconda.org/bioconda", "nvidia"}
	pip := []string{"  - pip:", "      - cowsay==6.1", "      - labtool @ git+https://github.com/lab/labtool@abc123"}
	for _, tc := range []struct {
		name string
		opts EnvironmentOptions
		deps []string
	}{
		{"recorded", EnvironmentOptions{}, []string{"  - python=3.12.5", "  - star=2.7"}},
		{"builds", EnvironmentOptions{Builds: true}, []string{"  - python=3.12.5=h2ad013b_0", "  - star=2.7=0"}},
		{"subdirs", EnvironmentOptions{Subdirs: true}, []string{"  - bioconda/noarch::star=2.7", "  - conda-forge/linux-64::python=3.12.5"}},
		{"specs", EnvironmentOptions{Specs: []string{"star>=2", "python"}}, []string{"  - python", "  - star>=2"}},
	} {
		got, err := cowEnv().Environment(priority, tc.opts)
		if err != nil {
			t.Fatal(err)
		}
		want := lines(slices.Concat([]string{"channels:", "  - conda-forge", "  - bioconda", "dependencies:"}, tc.deps, pip)...)
		if string(got) != want {
			t.Errorf("%s:\n%s\nwant:\n%s", tc.name, got, want)
		}
	}
}

func TestIsExplicitNeedsTheMarker(t *testing.T) {
	for _, text := range []string{"# platform: linux-64\n@EXPLICIT\n", "@CONDATAINER-EXPLICIT\n"} {
		if !IsExplicit([]byte(text)) {
			t.Errorf("%q was not explicit", text)
		}
	}
	for _, text := range []string{"samtools=1.22\nbwa\n", "notes\n@EXPLICITLY\n", ""} {
		if IsExplicit([]byte(text)) {
			t.Errorf("%q was taken for an explicit spec", text)
		}
	}
}

// Only a line that names a package is for pip.
func TestPipRequirements(t *testing.T) {
	list := lines("pip before==1.0", "@CONDATAINER-EXPLICIT", forge+"a-1-0.conda#d41d8cd98f00b204e9800998ecf8427e",
		"pip cowsay==6.1", "pip tool[x] @ https://lab.org/tool.whl", "# pip packages are below", "pip foo")
	if got, want := PipRequirements([]byte(list)), []string{"cowsay==6.1", "tool[x] @ https://lab.org/tool.whl"}; !slices.Equal(got, want) {
		t.Errorf("requirements = %q, want %q", got, want)
	}
}

// Micromamba gets a list it can read, and a line that is no package stays for it to refuse.
func TestForMicromamba(t *testing.T) {
	conda := forge + "a-1-0.conda#" + sumA
	got, ok := ForMicromamba([]byte(lines("@CONDATAINER-EXPLICIT", conda, "pip cowsay==6.1", "pip foo")))
	if want := lines("@EXPLICIT", conda, "pip foo"); !ok || string(got) != want {
		t.Errorf("list = %q (%v), want %q", got, ok, want)
	}
	for _, text := range []string{lines("@EXPLICIT", conda), "dependencies:\n  - python\n"} {
		if _, ok := ForMicromamba([]byte(text)); ok {
			t.Errorf("%q was rewritten", text)
		}
	}
}

// Conda can read an exported list that has all the packages. One that would lose its pip packages keeps the other marker.
func TestForExport(t *testing.T) {
	link := forge + "a-1-0.conda#" + sumA
	for text, want := range map[string]string{
		lines("@CONDATAINER-EXPLICIT", link):                    lines("@EXPLICIT", link),
		lines("@CONDATAINER-EXPLICIT", link, "pip cowsay==6.1"): lines("@CONDATAINER-EXPLICIT", link, "pip cowsay==6.1"),
	} {
		if got := string(ForExport([]byte(text))); got != want {
			t.Errorf("list = %q, want %q", got, want)
		}
	}
}

func TestListsPip(t *testing.T) {
	for text, want := range map[string]bool{
		"dependencies:\n  - python\n  - pip:\n    - cowsay==6.1\n":             true,
		"dependencies:\n  - python\n  - pip\n":                                 false,
		lines("@CONDATAINER-EXPLICIT", forge+"a-1-0.conda", "pip cowsay==6.1"): true,
		lines("@CONDATAINER-EXPLICIT", forge+"a-1-0.conda"):                    false,
	} {
		if got := ListsPip([]byte(text)); got != want {
			t.Errorf("ListsPip(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestWithoutChecksums(t *testing.T) {
	list := lines("@CONDATAINER-EXPLICIT", forge+"a-1-0.conda#"+sumA, "pip a @ https://lab.org/a.zip#sha256="+sumA+"&subdirectory=py",
		"pip b @ https://lab.org/b.whl#sha256="+sumA, "pip c @ git+https://lab.org/c@abc#subdirectory=py")
	want := lines("@CONDATAINER-EXPLICIT", forge+"a-1-0.conda", "pip a @ https://lab.org/a.zip#subdirectory=py",
		"pip b @ https://lab.org/b.whl", "pip c @ git+https://lab.org/c@abc#subdirectory=py")
	if got := string(WithoutChecksums([]byte(list))); got != want {
		t.Errorf("without checksums:\n%s\nwant:\n%s", got, want)
	}
}

func TestOrderChannels(t *testing.T) {
	tests := []struct {
		name     string
		exported []string
		priority []string
		want     []string
	}{
		{
			name:     "exporter order is alphabetical, not solve order",
			exported: []string{"bioconda", "conda-forge"},
			priority: []string{"conda-forge", "bioconda"},
			want:     []string{"conda-forge", "bioconda"},
		},
		{
			name:     "a configured channel that provided nothing is left out",
			exported: []string{"conda-forge"},
			priority: []string{"conda-forge", "bioconda"},
			want:     []string{"conda-forge"},
		},
		{
			name:     "an unconfigured channel is appended, sorted, never dropped",
			exported: []string{"nvidia", "conda-forge", "my-mirror"},
			priority: []string{"conda-forge"},
			want:     []string{"conda-forge", "my-mirror", "nvidia"},
		},
		{
			name:     "no priority at all still yields a total order",
			exported: []string{"bioconda", "conda-forge"},
			priority: nil,
			want:     []string{"bioconda", "conda-forge"},
		},
		{
			name:     "duplicates collapse",
			exported: []string{"conda-forge", "conda-forge"},
			priority: []string{"conda-forge"},
			want:     []string{"conda-forge"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := OrderChannels(tt.exported, tt.priority); !slices.Equal(got, tt.want) {
				t.Errorf("OrderChannels(%v, %v) = %v, want %v", tt.exported, tt.priority, got, tt.want)
			}
		})
	}
}

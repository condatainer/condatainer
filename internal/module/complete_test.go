package module

import (
	"errors"
	"slices"
	"testing"
)

// installedPool is the pool over a map of installed names.
func installedPool(installed ...string) Pool {
	names := map[string]bool{}
	for _, n := range installed {
		names[n] = true
	}
	return Pool{
		Has:      func(d Dep) (bool, error) { return names[d.NameVersion()], nil },
		Versions: HaveFrom(names),
	}
}

// A name is taken as written before the distro is added, and completes only to a version that starts with a digit.
func TestComplete(t *testing.T) {
	pool := installedPool("grch38/genome/gencode", "nvim", "samtools/1.9", "samtools/1.22", "samtools/1.30",
		"ubuntu24/r/4.6.1", "ubuntu24/r/4.6.0", "ubuntu24/xfce4")
	for raw, want := range map[string]string{
		"nvim":                            "nvim",
		"samtools":                        "samtools/1.30",
		"samtools/1":                      "samtools/1.30",
		"samtools/1 min=1.10 max=1.25":    "samtools/1.22",
		"samtools/1.22 min=1.10":          "samtools/1.22",
		"samtools/1.22 min=1.22 max=1.22": "samtools/1.22",
		"samtools/1 max=1.22":             "samtools/1.22",
		"samtools/1.22 min=1.23":          "",
		"samtools min=2":                  "",
		"ubuntu24/r/4.6":                  "ubuntu24/r/4.6.1",
		"r/4.6":                           "ubuntu24/r/4.6.1",
		"r":                               "ubuntu24/r/4.6.1",
		"r min=4.5":                       "ubuntu24/r/4.6.1",
		"ubuntu24/r max=4.6.0":            "ubuntu24/r/4.6.0",
		"xfce4":                           "ubuntu24/xfce4",
		"grch38/genome/gencode":           "grch38/genome/gencode",
		"grch38/genome":                   "",
		"grch38":                          "",
		"grch38/genome/gen":               "",
		"ubuntu24":                        "",
	} {
		dep, err := ParseDep(raw)
		if err != nil {
			t.Fatal(err)
		}
		m, found, err := Complete(dep, "ubuntu24", pool)
		if err != nil || m.Name != want || found != (want != "") {
			t.Errorf("%q = %q, %v, %v; want %q", raw, m.Name, found, err, want)
		}
	}
}

// A min= or max= that starts with letters lets the versions with those letters complete, and nothing else does.
func TestCompleteLetteredBound(t *testing.T) {
	pool := installedPool("fermi2/r170", "fermi2/r190", "fermi2/r204", "mixed/1.2", "mixed/r5",
		"ubuntu24/base", "ubuntu24/xfce4", "samtools/1.22")
	for raw, want := range map[string]string{
		"fermi2/r204":       "fermi2/r204",
		"fermi2":            "",
		"fermi2 min=r199":   "fermi2/r204",
		"fermi2 max=r190":   "fermi2/r190",
		"fermi2 min=r999":   "",
		"fermi2 min=999":    "",
		"fermi2/r2":         "",
		"mixed":             "mixed/1.2",
		"mixed min=r1":      "mixed/r5",
		"mixed min=1":       "mixed/1.2",
		"ubuntu24":          "",
		"ubuntu24 min=r1":   "",
		"samtools min=r1":   "",
		"samtools min=1.10": "samtools/1.22",
	} {
		dep, err := ParseDep(raw)
		if err != nil {
			t.Fatal(err)
		}
		m, found, err := Complete(dep, "", pool)
		if err != nil || m.Name != want || found != (want != "") {
			t.Errorf("%q = %q, %v, %v; want %q", raw, m.Name, found, err, want)
		}
	}
}

// Every pool answers a step before the next step starts.
func TestCompleteAsksEveryPoolBeforeTheNextStep(t *testing.T) {
	installed, offered := installedPool("ubuntu24/r/4.6.1"), installedPool("r/4.5.0")
	m, found, err := Complete(Dep{Name: "r"}, "ubuntu24", installed, offered)
	if err != nil || !found || m.Name != "r/4.5.0" || m.Pool != 1 {
		t.Errorf("got %+v, %v, %v", m, found, err)
	}
}

// A pool's Admit passes over a candidate and keeps the order: the name as written, then under the distro.
func TestCompleteAdmits(t *testing.T) {
	pool := installedPool("r/4.4.3", "r/4.4.2", "ubuntu24/r/4.4.3")
	var asked []string
	admit := func(name string) (bool, error) {
		asked = append(asked, name)
		return name == "ubuntu24/r/4.4.3", nil
	}
	pool.Admit = admit
	m, found, err := Complete(Dep{Name: "r", Version: "4.4.3"}, "ubuntu24", pool)
	if err != nil || !found || m.Name != "ubuntu24/r/4.4.3" || !m.Exact {
		t.Errorf("got %+v, %v, %v", m, found, err)
	}
	if len(asked) == 0 || asked[0] != "r/4.4.3" || slices.Contains(asked, "r/4.4.2") {
		t.Errorf("asked %v", asked)
	}
	boom := errors.New("boom")
	pool.Admit = func(string) (bool, error) { return false, boom }
	if _, _, err := Complete(Dep{Name: "r", Version: "4.4.3"}, "", pool); !errors.Is(err, boom) {
		t.Errorf("err = %v", err)
	}
}

func TestShortForm(t *testing.T) {
	for _, c := range [][3]string{{"ubuntu24", "ubuntu24/r/4.4", "r/4.4"}, {"ubuntu24", "samtools/1", "samtools/1"}, {"", "ubuntu24/r", "ubuntu24/r"}} {
		if got := ShortForm(c[0], c[1]); got != c[2] {
			t.Errorf("ShortForm(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// A version that is not numbered is picked only when written in full, or when a bound starts with its letters.
func TestNewestPicksNumberedVersions(t *testing.T) {
	for _, tt := range []struct {
		dep, want string
		versions  []string
	}{
		{"x", "v0.0.2", []string{"r204", "v0.0.2"}},
		{"x/v0", "v0.0.2", []string{"v0.0.2"}},
		{"x", "", []string{"r170", "r204"}},
		{"x min=r190", "r204", []string{"r170", "r204"}},
		{"x min=r190", "", []string{"1.2", "2.0"}},
		{"x/r204", "r204", []string{"r170", "r204"}},
	} {
		dep, _ := ParseDep(tt.dep)
		if got := ListOf(tt.versions).Newest(dep); got != tt.want {
			t.Errorf("Newest(%s) of %v = %q, want %q", tt.dep, tt.versions, got, tt.want)
		}
	}
}

func TestNumberedVersion(t *testing.T) {
	for version, want := range map[string]bool{
		"1.22": true, "2.7.11b": true, "10e": true, "v0.0.2": true,
		"": false, "v": false, "r204": false, "VR01.266": false, "dev": false, "gencode": false,
	} {
		if got := NumberedVersion(version); got != want {
			t.Errorf("NumberedVersion(%q) = %v, want %v", version, got, want)
		}
	}
}

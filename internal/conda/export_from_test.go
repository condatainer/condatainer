package conda

import "testing"

// A solver and a package record name a channel as a link, with the platform attached. They reduce to one name, or the key moves.
func TestChannelName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"bioconda", "bioconda"},
		{"https://conda.anaconda.org/bioconda/linux-64", "bioconda"},
		{"https://conda.anaconda.org/conda-forge/noarch", "conda-forge"},
		{"conda-forge/linux-64", "conda-forge"},
		{"conda-forge/label/main", "conda-forge/label/main"},
		{"https://repo.anaconda.com/pkgs/main", "pkgs/main"},
		{"https://prefix.dev/conda-forge", "https://prefix.dev/conda-forge"},
		{"https://me:secret@lab.org/t/to-ken/lab-tools/linux-64", "https://lab.org/lab-tools"},
		{"", ""},
	} {
		if got := channelName(tc.in); got != tc.want {
			t.Errorf("channelName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// FETCH lists only what is missing from the package cache, so a warm cache would
// silently shrink the package set — and with it the identity.
func TestResolvedPrefersLinkOverFetch(t *testing.T) {
	var d DryRun
	d.Actions.Fetch = []Package{{Name: "only-uncached"}}
	d.Actions.Link = []Package{{Name: "a"}, {Name: "b"}}
	if got := d.Resolved(); len(got) != 2 || got[0].Name != "a" {
		t.Fatalf("Resolved() = %#v, want the LINK set", got)
	}
	d.Actions.Link = nil
	if got := d.Resolved(); len(got) != 1 || got[0].Name != "only-uncached" {
		t.Fatalf("Resolved() = %#v, want the FETCH fallback", got)
	}
}

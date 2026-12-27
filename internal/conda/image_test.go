package conda

import (
	"reflect"
	"testing"
)

func TestParseCondaMetaFilename(t *testing.T) {
	for file, want := range map[string][2]string{
		"samtools-1.21-h50ea8bc_0.json":         {"samtools", "1.21"},
		"gcc_impl_linux-64-13.2.0-h1_0.json":    {"gcc_impl_linux-64", "13.2.0"},
		"font-ttf-dejavu-sans-mono-2.37-0.json": {"font-ttf-dejavu-sans-mono", "2.37"},
		"adaflow-v0.0.2-py_0.json":              {"adaflow", "v0.0.2"},
		"state.json":                            {},
	} {
		if name, version := parseCondaMetaFilename(file); name != want[0] || version != want[1] {
			t.Errorf("%s: %q %q, want %q", file, name, version, want)
		}
	}
}

// A package is the same one whatever channel, version or empty text a spec of the history has.
func TestHistoryNamesAPackageWithoutItsChannel(t *testing.T) {
	info := parseCondaHistory(`# update specs: ["bioconda::samtools=1.2", "https://h.org/c::bwa", "numpy>=2", ""]
# update specs: ["conda-forge::numpy=2.1"]
# remove specs: ["samtools", "bwa", ""]`)
	if info == nil || !reflect.DeepEqual(info.Specs, []string{"conda-forge::numpy=2.1"}) {
		t.Errorf("info = %+v, want only numpy", info)
	}
}

func TestParseCondarcChannels(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "channels then other key",
			in:   "channels:\n  - conda-forge\n  - bioconda\nchannel_priority: strict\n",
			want: []string{"conda-forge", "bioconda"},
		},
		{
			name: "quoted and blank lines",
			in:   "channel_priority: strict\nchannels:\n  - \"conda-forge\"\n\n  - bioconda\n",
			want: []string{"conda-forge", "bioconda"},
		},
		{
			name: "no channels key",
			in:   "channel_priority: strict\n",
			want: nil,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parseCondarcChannels(c.in); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

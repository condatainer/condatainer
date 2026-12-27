package freeze

import (
	"context"
	"path/filepath"
	"testing"
)

// A freeze over a snapshot leaves out what the image deleted and what it replaced, and keeps the rest.
func TestFreezeOverASnapshotDropsWhatTheImageReplaced(t *testing.T) {
	requireSquashfs(t)
	t.Parallel()
	dir := artifactDir(t)
	freeze := func(name string, opts Options) string {
		t.Helper()
		opts.Target, opts.CompressArgs, opts.Processors = filepath.Join(dir, name), "-comp zstd", 1
		res, err := Freeze(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		return res.Path
	}

	snapshot := freeze("snapshot.sqf", Options{Image: newImage(t, `cd upper
mkdir opt
mkdir "opt/new [1]"
mkdir "opt/new [1]/sub"
write /dev/null "opt/new [1]/old"
write /dev/null "opt/new [1]/sub/old"
ln "opt/new [1]/old" opt/linked
write /dev/null "opt/my file"
write /dev/null opt/kept`)})
	merged := freeze("merged.sqf", Options{Snapshot: snapshot, Image: newImage(t, `cd upper
mkdir opt
mkdir "opt/new [1]"
mkdir "opt/new [1]/sub"
ea_set "opt/new [1]" trusted.overlay.opaque y
write /dev/null "opt/new [1]/mine"
write /dev/null "opt/.wh.my file"`)})

	nodes, err := readArchive(context.Background(), merged)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]byte{}
	for _, n := range nodes {
		kinds[n.Path] = n.Kind
	}
	for p, want := range map[string]byte{
		"opt/kept":            '-',
		"opt/linked":          '-',
		"opt/my file":         'c',
		"opt/new [1]/mine":    '-',
		"opt/new [1]/old":     0,
		"opt/new [1]/sub":     'd',
		"opt/new [1]/sub/old": 0,
	} {
		if kinds[p] != want {
			t.Errorf("%s is %q in the archive, want %q", p, kinds[p], want)
		}
	}
}

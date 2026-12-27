package conda

import (
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestSetChannelsPreservesOtherConfig(t *testing.T) {
	in := []byte("# environment policy\nchannel_priority: strict\nchannels:\n  - defaults\nssl_verify: /etc/ssl/cert.pem\n")
	out, err := SetChannels(in, []string{"conda-forge", "bioconda"})
	if err != nil {
		t.Fatal(err)
	}
	channels, err := ParseChannels(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"conda-forge", "bioconda"}; !reflect.DeepEqual(channels, want) {
		t.Fatalf("channels = %v, want %v", channels, want)
	}
	text := string(out)
	for _, retained := range []string{"# environment policy", "channel_priority: strict", "ssl_verify: /etc/ssl/cert.pem"} {
		if !strings.Contains(text, retained) {
			t.Errorf("updated config lost %q:\n%s", retained, text)
		}
	}
}

func TestParseChannelsTakesAnEmptyKeyAsNoChannels(t *testing.T) {
	if got, err := ParseChannels([]byte("channels:\nssl_verify: true\n")); err != nil || len(got) != 0 {
		t.Errorf("channels = %v, %v; want none", got, err)
	}
}

func TestParseChannelsRejectsNonList(t *testing.T) {
	if _, err := ParseChannels([]byte("channels: conda-forge\n")); err == nil {
		t.Fatal("expected scalar channels to fail")
	}
}

// Channels and pins added at the same moment are all kept.
func TestChangesAtOnceAreAllKept(t *testing.T) {
	root := t.TempDir()
	env := &Environment{CondarcPath: filepath.Join(root, ".condarc"), PinnedPath: filepath.Join(root, "conda-meta", "pinned")}
	names := []string{"a", "b", "c", "d"}
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Go(func() {
			if _, err := env.ChangeChannel(name, ChannelAppend); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if err := AddPin(env.PinnedPath, name+" ==1"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if channels, err := ReadChannels(env.CondarcPath); err != nil || len(channels) != len(names) {
		t.Errorf("channels %v, %v; want %v", channels, err, names)
	}
	if pins, err := ReadPins(env.PinnedPath); err != nil || len(pins) != len(names) {
		t.Errorf("pins %v, %v; want one for each of %v", pins, err, names)
	}
}

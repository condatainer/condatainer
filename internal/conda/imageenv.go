package conda

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/image/squashfs"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrNoCondaMeta reports an image without a Conda environment at the place that was read.
var ErrNoCondaMeta = errors.New("no Conda environment")

// EnvironmentRecord is what the files of a Conda environment say about it.
type EnvironmentRecord struct {
	Installed
	// Priority is the channel order: that of the environment's .condarc, after the channels that only a package names.
	// A channel given with -c for one install is among the latter, and it came first in that install.
	Priority []string
	// Specs are the packages a person asked for. Never nil.
	Specs []string
}

// ReadImageEnvironment reads the environment at prefix in the images of layers, the lowest first, without a mount.
//   - A .sqf can only be the lowest. An .img goes on top of it as it does in a container, with what it deletes.
func ReadImageEnvironment(ctx context.Context, prefix string, layers ...string) (*EnvironmentRecord, error) {
	scratch, err := config.EnsureTmpDir()
	if err != nil {
		return nil, err
	}
	tree, err := os.MkdirTemp(scratch, "cnt-env-")
	if err != nil {
		return nil, err
	}
	defer utils.RemoveAllWritable(tree) //nolint:errcheck

	prefix = strings.Trim(prefix, "/")
	for _, layer := range layers {
		if utils.IsImg(layer) {
			err = ext3.Apply(ctx, layer, tree, func(p string, dir bool) bool { return isPackageRecord(prefix, p, dir) })
		} else {
			err = squashfs.ExtractFiles(layer, tree, prefixed(prefix, recordFiles)...)
		}
		if err != nil {
			return nil, err
		}
	}

	root, err := os.OpenRoot(tree)
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck
	env, err := fs.Sub(root.FS(), prefix)
	if err != nil {
		return nil, err
	}
	if _, err := fs.Stat(env, "conda-meta"); err != nil {
		return nil, fmt.Errorf("%w at /%s in %s", ErrNoCondaMeta, prefix, filepath.Base(layers[len(layers)-1]))
	}
	return ReadEnvironment(env)
}

// ReadEnvironment reads the environment whose files are env.
func ReadEnvironment(env fs.FS) (*EnvironmentRecord, error) {
	out := &EnvironmentRecord{Specs: []string{}}
	var err error
	if out.Installed, err = ReadInstalled(env, nil); err != nil {
		return nil, err
	}
	if history, err := fs.ReadFile(env, "conda-meta/history"); err == nil {
		if info := parseCondaHistory(string(history)); info != nil {
			out.Specs = info.Specs
		}
	}
	if condarc, err := fs.ReadFile(env, ".condarc"); err == nil {
		out.Priority = out.withUnlisted(parseCondarcChannels(string(condarc)))
	}
	return out, nil
}

// withUnlisted is priority after the channels of the packages that it does not name.
func (in Installed) withUnlisted(priority []string) []string {
	known := make([]string, len(priority))
	for i, channel := range priority {
		known[i] = channelName(channel)
	}
	unlisted := slices.DeleteFunc(in.Channels(), func(channel string) bool { return slices.Contains(known, channel) })
	return append(unlisted, known...)
}

// recordFiles are the files of an environment that say what it holds, as shell patterns. Old pip writes a record as one .egg-info file.
var recordFiles = []string{
	".condarc",
	"conda-meta/history",
	"conda-meta/*.json",
	"lib/python*/site-packages/*.dist-info/METADATA",
	"lib/python*/site-packages/*.dist-info/direct_url.json",
	"lib/python*/site-packages/*.egg-info",
	"lib/python*/site-packages/*.egg-info/PKG-INFO",
}

func prefixed(prefix string, patterns []string) []string {
	out := make([]string, len(patterns))
	for i, pattern := range patterns {
		out[i] = path.Join(prefix, pattern)
	}
	return out
}

// isPackageRecord reports whether p is one of recordFiles under prefix, or for a directory, whether it can hold one.
func isPackageRecord(prefix, p string, dir bool) bool {
	if !dir {
		return slices.ContainsFunc(prefixed(prefix, recordFiles), func(pattern string) bool {
			ok, _ := path.Match(pattern, p)
			return ok
		})
	}
	return slices.ContainsFunc(prefixed(prefix, recordFiles), func(pattern string) bool {
		for pattern = path.Dir(pattern); pattern != "."; pattern = path.Dir(pattern) {
			if ok, _ := path.Match(pattern, p); ok {
				return true
			}
		}
		return false
	})
}

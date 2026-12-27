package helper

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrIndexEntry reports a helper index entry a build cannot use.
var ErrIndexEntry = errors.New("unusable helper index entry")

// RemoteScriptEntry is one helper a source offers.
type RemoteScriptEntry struct {
	Path        string          `json:"path"`
	Description string          `json:"description,omitempty"`
	SHA256      string          `json:"sha256"`                // of the script bytes, hex
	MinVersion  string          `json:"min_version,omitempty"` // the script's #MIN_VERSION:
	Source      *catalog.Source `json:"-"`                     // the source it came from
}

// TooNew is the release the offered script needs when this client is below it, else "".
func (e RemoteScriptEntry) TooNew() string {
	if e.MinVersion != "" && lifecycle.Against(e.MinVersion) == lifecycle.Below {
		return e.MinVersion
	}
	return ""
}

// ReadOffers reads the helpers every configured source offers, merged with earlier sources winning.
//   - A source with no helper index contributes nothing.
//   - A source whose index cannot be read, or is read from an expired cache, is logged as a warning, unless the catalog already has it as such.
//   - It is an error when no helper is found and an index cannot be read.
func ReadOffers(ctx context.Context) (map[string]RemoteScriptEntry, error) {
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return nil, err
	}
	log := logging.FromContext(ctx)

	merged := map[string]RemoteScriptEntry{}
	var firstErr error
	for _, src := range cat {
		known := src.Err != nil || src.Stale
		meta, err := readHelperIndex(ctx, cat, src)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, catalog.ErrNotFound) {
			continue
		}
		if err != nil {
			if !known {
				log.Warn(fmt.Sprintf("Helpers of source %s cannot be read: %v", src.Name, err))
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if src.Stale && !known {
			log.Warn(fmt.Sprintf("Source %s was not refreshed; its cached helper index is used", src.Name))
		}
		for name, entry := range meta {
			if _, exists := merged[name]; !exists {
				entry.Source = src
				merged[name] = entry
			}
		}
	}

	if len(merged) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return merged, nil
}

// readHelperIndex lists the helpers a source offers.
//   - A directory source is scanned for helpers/, and has no index to read. A file that does not read is left out with a warning.
//   - An HTTP source lists them in index/helpers.json.gz.
func readHelperIndex(ctx context.Context, cat catalog.Catalog, src *catalog.Source) (map[string]RemoteScriptEntry, error) {
	if files, local, err := src.HelperFiles(); local {
		if err != nil {
			return nil, err
		}
		scripts := make(map[string]RemoteScriptEntry, len(files))
		for _, file := range files {
			data, err := src.ReadFresh(ctx, file)
			if err != nil {
				logging.FromContext(ctx).Warn(fmt.Sprintf("Helper %s of source %s cannot be read: %v", filepath.Base(file), src.Name, err))
				continue
			}
			sum := sha256.Sum256(data)
			h, _ := helperscript.Parse(file, data) // a header that does not read still lists what did
			scripts[filepath.Base(file)] = RemoteScriptEntry{Path: file, Description: h.Desc, SHA256: hex.EncodeToString(sum[:]), MinVersion: h.MinVersion}
		}
		return scripts, nil
	}
	data, err := cat.ReadPath(ctx, src, catalog.HelperIndex)
	if err != nil {
		return nil, err
	}
	plain, err := gunzip(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", src.Name, catalog.HelperIndex, err)
	}
	return decodeHelperIndex(plain)
}

func decodeHelperIndex(data []byte) (map[string]RemoteScriptEntry, error) {
	var meta map[string]RemoteScriptEntry
	if err := catalog.DecodeIndex(data, "helpers", &meta); err != nil {
		return nil, fmt.Errorf("failed to parse helper index: %w", err)
	}
	for name, entry := range meta {
		// The name becomes a file name in the helper folder.
		if name != filepath.Base(name) || strings.HasPrefix(name, ".") {
			return nil, fmt.Errorf("%w: %q is not a file name", ErrIndexEntry, name)
		}
		if entry.SHA256 == "" {
			return nil, fmt.Errorf("%w: %q has no sha256", ErrIndexEntry, name)
		}
	}
	return meta, nil
}

func gunzip(data []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

// ErrNotScript reports a downloaded helper whose first line is not an allowed interpreter line.
var ErrNotScript = errors.New("not a script")

// writeExecutable replaces the file at destPath with data and makes it executable.
func writeExecutable(destPath string, data []byte) error {
	out, err := utils.CreateFileWritable(destPath)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := out.Write(data); err != nil {
		return err
	}
	return utils.MakeExecutable(destPath)
}

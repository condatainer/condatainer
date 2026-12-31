package build

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/utils"
)

// postShells are the %post -c interpreters that read export lines.
var postShells = map[string]bool{"sh": true, "bash": true, "dash": true, "ash": true, "zsh": true, "ksh": true}

// postOf reports whether a stage has a %post, and whether Apptainer runs it in a shell. The last -c written decides.
func postOf(stage []byte) (has, shell bool) {
	shell = true
	for _, line := range strings.Split(string(stage), "\n") {
		if !recipe.IsPostLine(line) {
			continue
		}
		has = true
		words := strings.Fields(line)
		if i := slices.Index(words, "-c"); i >= 0 && i+1 < len(words) {
			shell = postShells[path.Base(words[i+1])]
		}
	}
	return has, shell
}

// addToDefinition returns def with what a build brings in added to every stage that has a %post.
//   - Each %post run by a shell starts with the export lines, since a host variable does not reach it.
//   - A %files section at the end of the stage copies each input in. The recipe's own %files stay as written.
func addToDefinition(def []byte, copies, exports []string) []byte {
	var out bytes.Buffer
	for _, stage := range splitStages(def) {
		has, shell := postOf(stage)
		for _, line := range strings.SplitAfter(string(stage), "\n") {
			out.WriteString(line)
			if !shell || !recipe.IsPostLine(line) {
				continue
			}
			if !strings.HasSuffix(line, "\n") {
				out.WriteString("\n")
			}
			for _, export := range exports {
				fmt.Fprintf(&out, "export %s\n", export)
			}
		}
		if has && len(copies) > 0 {
			out.WriteString("\n%files\n")
			for _, line := range copies {
				fmt.Fprintf(&out, "    %s\n", line)
			}
		}
	}
	return out.Bytes()
}

// writeBuildDef writes the copy of def Apptainer builds from, with the build variables and the inputs written in.
//   - It returns "" when nothing is added, and def is then built as it is.
func (b *BuildObject) writeBuildDef(def []byte) (string, error) {
	copies := make([]string, 0, len(b.spec.Source.Inputs))
	for _, input := range b.spec.Source.Inputs {
		file := b.inputFiles[input.Name]
		host := filepath.Join(b.inputDir(), input.Name, file)
		copies = append(copies, `"`+host+`" `+path.Join(InputPath, input.Name, file))
	}
	exports := append(jobscript.ResourceEnvVars(buildResources(b.scriptSpecs)),
		inputEnvFor(b.spec.Source.Inputs, b.inputFiles)...)
	exports = append(exports, activateScriptVar+"="+utils.ShellQuote(osActivateScript(b.spec.Image.Name)))
	data := addToDefinition(def, copies, exports)
	if bytes.Equal(data, def) {
		return "", nil
	}
	out := filepath.Join(b.ws.Root, "cnt-build.def")
	if err := os.WriteFile(out, data, utils.PermFile); err != nil {
		return "", fmt.Errorf("failed to write the definition to build from: %w", err)
	}
	return out, nil
}

// removeAdded takes the inputs out of a built sandbox, and puts record in place of Apptainer's copy of the definition it was given.
//   - That copy holds the added lines: host paths, and so likely the username, and this build's variables.
//   - The file is removed and created again, so a link left there is not written through.
func removeAdded(sandbox string, record []byte) error {
	if err := utils.RemoveAllWritable(filepath.Join(sandbox, InputPath)); err != nil {
		return fmt.Errorf("cannot remove the inputs from the image: %w", err)
	}
	dir := filepath.Join(sandbox, ".singularity.d")
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("cannot replace the definition recorded in the image: it has no .singularity.d directory")
	}
	copied := filepath.Join(dir, "Singularity")
	if err := os.Remove(copied); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot replace the definition recorded in the image: %w", err)
	}
	file, err := utils.CreateFileNew(copied)
	if err != nil {
		return fmt.Errorf("cannot replace the definition recorded in the image: %w", err)
	}
	_, err = file.Write(record)
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("cannot replace the definition recorded in the image: %w", err)
	}
	return nil
}

package build

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/utils"
)

// addInputs returns def with the inputs given to every stage that has a %post.
//   - A %files section at the end of the stage copies each one in. The recipe's own %files stay as written.
//   - Each %post starts by exporting the variables that name them, since a host variable does not reach it.
func addInputs(def []byte, copies, exports []string) []byte {
	var out strings.Builder
	for _, stage := range splitStages(def) {
		hasPost := false
		for _, line := range strings.SplitAfter(string(stage), "\n") {
			out.WriteString(line)
			if !recipe.IsPostLine(line) {
				continue
			}
			hasPost = true
			if !strings.HasSuffix(line, "\n") {
				out.WriteString("\n")
			}
			for _, export := range exports {
				fmt.Fprintf(&out, "export %s\n", export)
			}
		}
		if hasPost {
			out.WriteString("\n%files\n")
			for _, line := range copies {
				fmt.Fprintf(&out, "    %s\n", line)
			}
		}
	}
	return []byte(out.String())
}

// writeInputDef writes the definition Apptainer builds from when there are inputs, and returns its path.
func (b *BuildObject) writeInputDef(def []byte) (string, error) {
	copies := make([]string, 0, len(b.spec.Source.Inputs))
	for _, input := range b.spec.Source.Inputs {
		file := b.inputFiles[input.Name]
		host := filepath.Join(b.inputDir(), input.Name, file)
		copies = append(copies, `"`+host+`" `+path.Join(InputPath, input.Name, file))
	}
	out := filepath.Join(b.ws.Root, "cnt-inputs.def")
	data := addInputs(def, copies, inputEnvFor(b.spec.Source.Inputs, b.inputFiles))
	if err := os.WriteFile(out, data, utils.PermFile); err != nil {
		return "", fmt.Errorf("failed to write the definition with its inputs: %w", err)
	}
	return out, nil
}

// removeInputs takes the inputs out of a built sandbox, and puts record in place of Apptainer's copy of the definition it was given.
//   - That copy names host paths, and so likely the username.
//   - The file is removed and created again, so a link left there is not written through.
func removeInputs(sandbox string, record []byte) error {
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

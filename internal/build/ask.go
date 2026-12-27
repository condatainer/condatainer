package build

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/utils"
)

// CanAsk reports that a recipe's questions can be answered: someone is at a terminal, or answers are piped in.
//   - With --yes there is no answer to give, so it is false.
func CanAsk() bool {
	return !utils.ShouldAnswerYes() && (utils.IsInteractiveShell() || utils.IsStdinPiped())
}

// AskInputs puts each prompt of name's recipe and returns the replies in order. A reply naming a file is made absolute.
//   - The prompt goes to stderr, so a document on stdout stays whole.
func AskInputs(ctx context.Context, name string, prompts []string) ([]string, error) {
	log := logging.FromContext(ctx)
	var answers []string
	for _, prompt := range prompts {
		msg := strings.ReplaceAll(prompt, `\\n`, "\n")
		msg = strings.ReplaceAll(msg, "\\n", "\n")
		for _, line := range strings.Split(msg, "\n") {
			log.Info(line, "kind", "note")
		}
		fmt.Fprint(os.Stderr, "Enter here: ")
		input, err := utils.ReadLineContext(ctx)
		if err != nil {
			return nil, err
		}
		// A piped reply is not echoed, so nothing else ends the prompt's line.
		if !utils.IsInteractiveShell() {
			fmt.Fprintln(os.Stderr)
		}
		// A path is made absolute where it was typed, so a submitted job finds the same file.
		if path, ok := localFile(strings.TrimSpace(input)); ok {
			input = path
		}
		answers = append(answers, input)

		// Only where someone is being asked: a job reading piped answers on a
		// node was checked when they were typed, on the login node.
		if utils.IsInteractiveShell() {
			warnIfLinkLacksVersion(log, name, input)
		}
	}
	return answers, nil
}

// CheckAnswers refuses a reply that is neither an http or https link nor a file that exists. The refusal does not echo it.
func CheckAnswers(answers []string) error {
	for _, answer := range answers {
		answer = strings.TrimSpace(answer)
		if _, ok := localFile(answer); !ok && !isLink(answer) {
			return fmt.Errorf("an answer must be an http or https download link, or the path of a file that exists")
		}
	}
	return nil
}

// JobInput is what follows a command in a job script so that it reads overrides, as OverrideLines writes them, and then answers on its standard input, or "" for neither.
//   - --input - makes the command read the overrides. The answers are read when it asks.
func JobInput(overrides, answers []string) string {
	if len(overrides)+len(answers) == 0 {
		return ""
	}
	flag := ""
	if len(overrides) > 0 {
		flag = " --input " + StdinInput
	}
	return flag + " << 'CNT_INPUTS_EOF'\n" + strings.Join(slices.Concat(overrides, answers), "\n") + "\nCNT_INPUTS_EOF"
}

// LockedInputs is what a rebuild of a locked artifact reads of its recipe's inputs.
type LockedInputs struct {
	// Declared are the names of every input that applies on this machine.
	Declared []string
	// Asked are the asked inputs, in the order their answers are given.
	Asked []recipe.Asked
}

// ReadLockedInputs reads the inputs of the recipe a rebuild of manifest runs from its vendored sources.
func ReadLockedInputs(manifest meta.Manifest, sources map[string][]byte) (LockedInputs, error) {
	_, runnable, err := readLockedRecipe(manifest, sources)
	if err != nil {
		return LockedInputs{}, err
	}
	inputs, _ := runnable.InputsFor(meta.NativeArch())
	var out LockedInputs
	for _, src := range inputs {
		out.Declared = append(out.Declared, src.Name)
	}
	out.Asked = runnable.Asked(meta.NativeArch())
	return out, nil
}

// LockedPrompts is the questions a rebuild of manifest from its vendored sources asks, in the order its answers are given.
//   - An input named with --input in ctx is not asked.
func LockedPrompts(ctx context.Context, manifest meta.Manifest, sources map[string][]byte) ([]string, error) {
	read, err := ReadLockedInputs(manifest, sources)
	if err != nil {
		return nil, err
	}
	overrides := overridesOf(ctx)
	var prompts []string
	for _, asked := range read.Asked {
		if _, ok := overrides[asked.Name]; !ok {
			prompts = append(prompts, asked.Prompt)
		}
	}
	return prompts, nil
}

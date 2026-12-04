package build

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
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

// AnswerInput is what follows a command in a job script so that it reads answers on its standard input, or "" for none.
func AnswerInput(answers []string) string {
	if len(answers) == 0 {
		return ""
	}
	return " << 'CNT_INPUTS_EOF'\n" + strings.Join(answers, "\n") + "\nCNT_INPUTS_EOF"
}

// LockedPrompts is the questions a rebuild of manifest from its vendored sources asks, in the order its answers are given.
func LockedPrompts(manifest meta.Manifest, sources map[string][]byte) ([]string, error) {
	_, runnable, err := readLockedRecipe(manifest, sources)
	if err != nil {
		return nil, err
	}
	return runnable.Prompts(meta.NativeArch()), nil
}

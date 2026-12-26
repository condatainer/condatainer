package cmd

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/shell"
	"github.com/spf13/cobra"
)

// completionAlias is an extra command name to register completion for (--alias).
var completionAlias string

// bashCompletionFallback defines minimal stubs for _get_comp_words_by_ref and
// _init_completion so that the generated script works on systems that do not
// have the bash-completion package installed.
const bashCompletionFallback = `
# Minimal fallback for systems without the bash-completion package
if ! type _get_comp_words_by_ref &>/dev/null; then
    _get_comp_words_by_ref() {
        while [[ $# -gt 0 ]]; do
            case $1 in
                -n) shift 2 ;;
                cur)   cur=${COMP_WORDS[COMP_CWORD]} ;;
                prev)  prev=${COMP_WORDS[COMP_CWORD-1]} ;;
                words) words=("${COMP_WORDS[@]}") ;;
                cword) cword=$COMP_CWORD ;;
            esac
            shift
        done
    }
fi
if ! type _init_completion &>/dev/null; then
    _init_completion() {
        COMPREPLY=()
        while [[ $1 == -* ]]; do shift; [[ $1 == -n ]] && shift; done
        cur=${COMP_WORDS[COMP_CWORD]}
        prev=${COMP_WORDS[COMP_CWORD-1]}
        words=("${COMP_WORDS[@]}")
        cword=$COMP_CWORD
        return 0
    }
fi
`

// newCompletionCmd builds the completion command. The top-level one is hidden and runs the same code as `shell completion`.
func newCompletionCmd(hidden bool) *cobra.Command {
	cmd := &cobra.Command{
		Hidden: hidden,
		Use:    "completion [flags] [bash|zsh|fish]",
		Short:  "Generate shell completion script",
		Long: `Generate a shell completion script for condatainer.

- Without a shell argument, the current shell is detected.
- An alias takes effect only when the script is loaded from your shell rc file.
- ` + "`condatainer shell init`" + ` writes the lines that load it.`,
		Example: `  Bash:
  # Current session
  source <(condatainer shell completion bash)

  Zsh:
  # Current session
  source <(condatainer shell completion zsh)
  # All sessions (install once)
  condatainer shell completion zsh > "${fpath[1]}/_condatainer"

  Fish:
  # Current session
  condatainer shell completion fish | source
  # All sessions (install once)
  condatainer shell completion fish > ~/.config/fish/completions/condatainer.fish`,
		ValidArgs: shell.Choices.Names(),
		Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		Run:       runCompletion,
	}
	cmd.Flags().StringVar(&completionAlias, "alias", "",
		"Define a short alias (e.g. cnt) and complete it too")
	return cmd
}

func runCompletion(cmd *cobra.Command, args []string) {
	var name string
	if len(args) > 0 {
		name = args[0]
	} else {
		detected, err := detectCompletionShell()
		if err != nil {
			ExitWithError("%v.\nSpecify it explicitly: `condatainer shell completion bash|zsh|fish`", err)
		}
		name = detected
	}

	if completionAlias != "" && !shell.ValidAlias(completionAlias) {
		ExitWithError("%v %q: use letters, digits, '-' or '_' only", shell.ErrInvalidAlias, completionAlias)
	}
	bin := cmd.Root().Name()

	switch name {
	case "bash":
		// Generate to buffer so we can post-process
		var buf bytes.Buffer
		if err := cmd.Root().GenBashCompletionV2(&buf, true); err != nil {
			_ = cmd.Root().GenBashCompletion(&buf)
		}
		// Post-process to handle -- and add overlay fzf support
		script := postProcessBashCompletion(buf.String())
		os.Stdout.WriteString(script + bashAliasBinding(bin, completionAlias))
	case "zsh":
		// Generate to buffer so we can post-process
		var buf bytes.Buffer
		cmd.Root().GenZshCompletion(&buf)
		script := postProcessZshCompletion(buf.String())
		os.Stdout.WriteString(script + zshAliasBinding(bin, completionAlias))
	case "fish":
		// Generate to buffer so we can post-process
		var buf bytes.Buffer
		cmd.Root().GenFishCompletion(&buf, true)
		script := postProcessFishCompletion(buf.String())
		os.Stdout.WriteString(script + fishAliasBinding(script, bin, completionAlias))
	}
}

// bashAliasBinding defines the alias and binds it to the generated completion
// function. Empty when no alias was requested.
func bashAliasBinding(name, alias string) string {
	if alias == "" {
		return ""
	}
	return fmt.Sprintf(`
alias %[2]s=%[1]s
if [[ $(type -t compopt) = "builtin" ]]; then
    complete -o default -F __start_%[1]s %[2]s
else
    complete -o default -o nospace -F __start_%[1]s %[2]s
fi
`, name, alias)
}

// zshAliasBinding defines the alias and binds it to the generated completion
// function. Empty when no alias was requested.
func zshAliasBinding(name, alias string) string {
	if alias == "" {
		return ""
	}
	return fmt.Sprintf("\nalias %[2]s=%[1]s\ncompdef _%[1]s %[2]s\n", name, alias)
}

// fishAliasBinding mirrors the script's 'complete -c <name>' lines onto alias.
//   - Fish binds each command separately, so the lines are duplicated verbatim.
//   - Empty when no alias was requested.
func fishAliasBinding(script, name, alias string) string {
	if alias == "" {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nalias %s %s\n", alias, name)
	prefix := "complete -c " + name + " "
	for _, line := range strings.Split(script, "\n") {
		if strings.HasPrefix(line, prefix) {
			fmt.Fprintf(&b, "complete -c %s %s\n", alias, strings.TrimPrefix(line, prefix))
		}
	}
	return b.String()
}

// directivePicker marks completions that hold installed overlay names. The
// scripts offer those in fzf when it is installed. The bit is above cobra's own.
const directivePicker cobra.ShellCompDirective = 1 << 10

// pickerBit is directivePicker as the scripts write it.
var pickerBit = strconv.Itoa(int(directivePicker))

// postProcessBashCompletion modifies the generated bash completion script
func postProcessBashCompletion(script string) string {
	// 0. Prepend fallback stubs for systems without bash-completion installed
	script = bashCompletionFallback + script

	// 1. Use file completion after --. Only the words before the cursor count,
	// since a -- under the cursor is the start of a flag.
	oldCode := `args=("${words[@]:1}")
    requestComp="${words[0]} __complete ${args[*]}"`

	newCode := `args=("${words[@]:1}")
    for word in "${words[@]:0:cword}"; do
        if [[ "$word" == "--" ]]; then
            return
        fi
    done
    requestComp="${words[0]} __complete ${args[*]}"`

	script = strings.Replace(script, oldCode, newCode, 1)

	// 2. Hide short flags, then add the fzf picker for installed overlays.
	// Both are injected at the same anchor so there is only one replacement to keep
	// in sync: the line where 'out' holds the candidates with the directive removed.
	fzfInject := `# Bash lists short and long flags on separate lines, doubling the candidate
    # list. Drop the short forms when completing a flag.
    if [[ -n ${out} && ${cur} == -* ]]; then
        out=$(printf '%s\n' "${out}" | grep -vE '^-[a-zA-Z0-9]([[:space:]]|$)')
    fi

    __condatainer_debug "The completions are: ${out}"

    # Pick an installed overlay in fzf.
    # 'out' ends in a newline, which would be an empty entry.
    local names="${out%$'\n'}"
    if (( directive & ` + pickerBit + ` )) && [[ "$cur" != -* && "$names" == *$'\n'* ]] &&
       command -v fzf >/dev/null 2>&1; then
        local selection
        selection=$(echo "$names" | fzf --reverse --header="Select overlay" --query="$cur" --select-1 --exit-0)
        if [[ -n "$selection" ]]; then
            out="$selection"
        fi
    fi`

	script = strings.Replace(script, `__condatainer_debug "The completions are: ${out}"`, fzfInject, 1)

	return script
}

// postProcessZshCompletion modifies the generated zsh completion script
// EXPERIMENTAL: zsh completion is not tested and may have edge cases. Feedback welcome.
func postProcessZshCompletion(script string) string {
	// Add the fzf picker for installed overlays.
	fzfInject := `    __condatainer_debug "completions: ${out}"

    # Pick an installed overlay in fzf.
    if (( directive & ` + pickerBit + ` )) && [[ "$lastParam" != -* && "$out" == *$'\n'* ]] &&
       command -v fzf >/dev/null 2>&1; then
        zle -I
        local selection
        selection=$(echo "$out" | fzf --height 40% --reverse --header="Select overlay" --query="$lastParam" --select-1 --exit-0)
        if [[ -n "$selection" ]]; then
            out="$selection"
        fi
    fi`

	script = strings.Replace(script, `__condatainer_debug "completions: ${out}"`, fzfInject, 1)

	return script
}

// postProcessFishCompletion modifies the generated fish completion script
// EXPERIMENTAL: fish completion is not tested and may have edge cases. Feedback welcome.
func postProcessFishCompletion(script string) string {
	// Add the fzf picker for installed overlays.
	// Note: We try to match the line where results are captured.
	// Cobra sometimes generates 'eval' and sometimes not depending on version.
	// We handle the standard pattern found in recent versions.
	// Match cobra v1.10.x generated format (eval, no extra redirect)
	target := `set -l results (eval $requestComp 2> /dev/null)`
	if !strings.Contains(script, target) {
		// Older cobra without 'eval'
		target = `set -l results ($requestComp 2> /dev/null)`
	}

	fzfInject := target + `

    # Pick an installed overlay in fzf.
    if type -q fzf; and test (count $results) -gt 2
        set -l directive (string sub --start 2 -- $results[-1])
        if string match -qr '^[0-9]+$' -- "$directive"
            and test (math (math --scale 0 $directive / ` + pickerBit + `) % 2) -eq 1
            and not string match -q -- "-*" (commandline -t)
            and not contains -- "--" $args
            set -l selection (string join \n $results[1..-2] | fzf --height 40% --reverse --select-1 --exit-0 --query (commandline -t) --header "Select overlay")
            if test -n "$selection"
                set results $selection $results[-1]
            end
        end
    end`

	return strings.Replace(script, target, fzfInject, 1)
}

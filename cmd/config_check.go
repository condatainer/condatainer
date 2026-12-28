package cmd

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var (
	checkLayer   string
	checkVerbose bool
	checkStrict  bool
	checkFix     bool
	checkKeepOld bool
	checkDryRun  bool
)

// configFinding is one thing `config check` reports.
type configFinding struct {
	Where   string // file:line, or the environment variable
	Message string
	Problem bool // a problem fails the command; the rest is information
	Warning bool // shown without --verbose, and does not fail the command

	// Deprecated marks a name that still works but has a replacement. --strict makes it a problem.
	Deprecated bool
	// Rename is set for an old name that --fix can rewrite.
	Rename *settings.Alias
	Key    string // the key as written in the file
	Layer  string // the layer the key is in
	// Fixed is set for a rename that --fix made or, with --dry-run, would make.
	Fixed bool
}

var configCheckCmd = &cobra.Command{
	Use:   "check",
	Args:  cobra.NoArgs,
	Short: "Check the config files and variables for mistakes",
	Long: `Check the config files and the ` + settings.EnvPrefix + `* variables for mistakes.

Problems, which make it exit 1:
- A file that cannot be read.
- A key or variable that does not exist, or was removed.
- A key that is set twice in one file.
- A value that its key does not accept, or that is wrong for this machine.

Renamed and deprecated names are listed too. They still work.

` + configLayersHelp,
	SilenceUsage: true,
	Run: func(cmd *cobra.Command, args []string) {
		if !checkFix && (checkDryRun || checkKeepOld) {
			ExitWithError("--dry-run and --keep-old need --fix")
		}
		if checkFix && checkLayer == "" {
			ExitWithError("--fix rewrites one layer at a time: add -l user, -l extra-root or -l cnt-root")
		}
		layers, bad, err := checkTargetLayers(checkLayer)
		if err != nil {
			ExitWithError("%v", err)
		}
		findings := append(badFileFindings(bad), checkConfig(layers, os.Environ())...)
		if checkFix {
			findings = fixRenames(findings, fixOptions{keepOld: checkKeepOld, dryRun: checkDryRun})
		}
		problems := 0
		for _, f := range findings {
			switch {
			case f.Problem || (checkStrict && f.Deprecated):
				problems++
			case !checkVerbose && !f.Warning && !f.Deprecated && !f.Fixed:
				continue
			}
			fmt.Printf("%s: %s\n", f.Where, f.Message)
		}
		if problems > 0 {
			utils.PrintError("%s found", utils.Count(problems, "problem"))
			os.Exit(ExitCodeError)
		}
		utils.PrintMessage("Config is valid: %s and the environment", utils.Count(len(layers), "file"))
	},
}

func init() {
	layerFlag(configCheckCmd, &checkLayer, "Check only this layer", " (default: every layer)")
	configCheckCmd.Flags().BoolVar(&checkStrict, "strict", false, "Also fail on a renamed or deprecated name")
	configCheckCmd.Flags().BoolVar(&checkFix, "fix", false, "Rewrite renamed keys to their new names (needs -l)")
	configCheckCmd.Flags().BoolVar(&checkKeepOld, "keep-old", false, "With --fix, keep the old name beside the new one, for older versions")
	configCheckCmd.Flags().BoolVar(&checkDryRun, "dry-run", false, "With --fix, show the changes and write nothing")
	configCheckCmd.Flags().BoolVarP(&checkVerbose, "verbose", "v", false, "Also show values that a higher layer overrides")
}

// checkTargetLayers returns the layers to check and the files that cannot be read: the loaded ones, or the file of one named layer.
func checkTargetLayers(layer string) ([]*config.Layer, []*config.BadFileError, error) {
	if layer == "" {
		return config.GetConfigLayers(), config.BadFiles(), nil
	}
	path, typ, err := config.ResolveReadableConfigPath(layer)
	if err != nil {
		return nil, nil, err
	}
	if !utils.FileExists(path) {
		return nil, nil, fmt.Errorf("the %s layer has no config file: %s", typ, path)
	}
	l, err := config.ReadLayer(path, typ)
	if bad := (*config.BadFileError)(nil); errors.As(err, &bad) {
		return nil, []*config.BadFileError{bad}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return []*config.Layer{l}, nil, nil
}

// badFileFindings is a problem for each file that cannot be read.
func badFileFindings(bad []*config.BadFileError) []configFinding {
	var out []configFinding
	for _, b := range bad {
		out = append(out, configFinding{Where: b.Where(), Message: b.Reason, Problem: true})
	}
	return out
}

// checkConfig inspects layers and environment, in file order and then by variable name.
func checkConfig(layers []*config.Layer, environ []string) []configFinding {
	var out []configFinding
	for _, l := range layers {
		out = append(out, checkLayerFile(l)...)
	}
	return append(out, checkEnvironment(environ)...)
}

func checkLayerFile(l *config.Layer) []configFinding {
	var out []configFinding
	at := func(key string) string { return fmt.Sprintf("%s:%d", l.Path, l.Line(key)) }
	for _, r := range l.Repeats() {
		out = append(out, configFinding{Where: fmt.Sprintf("%s:%d", l.Path, r.Line), Message: fmt.Sprintf("%s is already set on line %d, so this one is ignored", r.Key, r.Read), Problem: true})
	}
	for _, p := range l.SourceProblems() {
		out = append(out, configFinding{Where: fmt.Sprintf("%s:%d", l.Path, p.Line), Message: p.Message, Problem: true})
	}
	for _, key := range l.Keys() {
		if key == "sources" || strings.HasPrefix(key, "sources.") {
			continue
		}
		k, ok := settings.Lookup(key)
		if !ok {
			out = append(out, unregisteredKey(l, key, at(key)))
			continue
		}
		stored, err := checkValue(k, l)
		if err != nil {
			out = append(out, configFinding{Where: at(key), Message: err.Error(), Problem: true})
			continue
		}
		if stored != "" {
			if err := k.Check(stored); err != nil {
				out = append(out, configFinding{Where: at(key), Message: fmt.Sprintf("%s %s: %v", key, stored, err), Problem: true})
			}
			if err := k.Caution(stored); err != nil {
				out = append(out, configFinding{Where: at(key), Message: err.Error(), Warning: true})
			}
		}
		if res, _ := settings.Resolve(key); !k.IsList() && res.Source != settings.SourceDefault && (res.Source != settings.SourceLayer || res.Layer != l.Type) {
			out = append(out, configFinding{Where: at(key), Message: fmt.Sprintf("%s in %s is overridden by %s", key, l.Type, overrider(res))})
		}
	}
	return out
}

// checkValue parses the value a layer holds for k with the key's own rules, and returns the form that would be stored.
func checkValue(k *settings.Key, l *config.Layer) (string, error) {
	if k.IsList() {
		list, ok := l.List(k.Name)
		if !ok && l.InConfig(k.Name) {
			return "", fmt.Errorf("%s holds a single value, not a list", k.Name)
		}
		var stored []string
		for _, e := range list {
			s, err := k.Parse(e)
			if err != nil {
				return "", err
			}
			stored = append(stored, s)
		}
		return strings.Join(stored, ","), nil
	}
	text, ok := l.Text(k.Name)
	if !ok {
		return "", fmt.Errorf("%s holds a list, not a single value", k.Name)
	}
	if text == "" {
		return "", nil
	}
	return k.Parse(text)
}

// unregisteredKey classifies a key in a file that no live key has: a renamed key, a removed one, or an unknown one.
func unregisteredKey(l *config.Layer, key, where string) configFinding {
	if k, a, ok := settings.LookupAlias(key); ok {
		f := configFinding{Where: where, Message: a.RenameMessage(), Deprecated: true, Rename: &a, Key: key, Layer: l.Type}
		if l.InConfig(k.Name) {
			if keptForOlderVersions(l, key, k, a) {
				f.Message = fmt.Sprintf("%s is kept beside %s for older versions", key, k.Name)
				f.Deprecated = false
			} else {
				f.Message += "; " + k.Name + " is also set to a different value, so this one is ignored"
			}
		}
		return f
	}
	if r, ok := settings.LookupRetired(key); ok {
		return configFinding{Where: where, Message: r.Text() + "; its value is ignored", Problem: true}
	}
	return configFinding{Where: where, Message: fmt.Sprintf("unknown key %q", key), Problem: true}
}

// keptForOlderVersions reports whether a layer holds an old name beside the new one with the same value.
func keptForOlderVersions(l *config.Layer, old string, k *settings.Key, a settings.Alias) bool {
	if k.IsList() {
		oldList, _ := l.List(old)
		newList, _ := l.List(k.Name)
		return slices.Equal(oldList, newList)
	}
	oldText, _ := l.Text(old)
	migrated, err := a.Migrate(oldText)
	newText, _ := l.Text(k.Name)
	return err == nil && migrated == newText
}

// fixOptions says how --fix may rewrite files.
type fixOptions struct {
	keepOld bool
	dryRun  bool
}

// fixRenames rewrites each renamed key a finding names, and returns the findings with those marked fixed.
func fixRenames(findings []configFinding, opts fixOptions) []configFinding {
	for i, f := range findings {
		if f.Rename == nil {
			continue
		}
		alreadyKept := !f.Deprecated
		if alreadyKept && opts.keepOld {
			continue
		}
		keep := opts.keepOld
		if !opts.dryRun {
			path, _, _ := strings.Cut(f.Where, ":")
			if err := config.RenameConfigKey(path, f.Key, f.Rename.New, f.Rename.Migrate, keep); err != nil {
				findings[i].Message += fmt.Sprintf(" (not fixed: %v)", err)
				continue
			}
		}
		findings[i].Message = fixMessage(f.Key, f.Rename.New, keep, opts.dryRun)
		findings[i].Deprecated = false
		findings[i].Fixed = true
	}
	return findings
}

// checkEnvironment reports every CNT_CONFIG_ variable that matches no key.
func checkEnvironment(environ []string) []configFinding {
	known := map[string]bool{}
	for _, k := range settings.Keys() {
		known[settings.EnvName(k.Name)] = true
	}
	renamed := map[string]settings.Alias{}
	for _, a := range settings.AllAliases() {
		renamed[settings.EnvName(a.Old)] = a
	}
	gone := map[string]settings.RetiredKey{}
	for _, r := range settings.RetiredKeys() {
		gone[settings.EnvName(r.Name)] = r
	}
	var names []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, settings.EnvPrefix) && !known[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	out := make([]configFinding, len(names))
	for i, name := range names {
		switch a, isOld := renamed[name]; {
		case isOld:
			out[i] = configFinding{Where: name, Message: fmt.Sprintf("deprecated%s; use %s", sinceWords(a.DeprecatedIn), settings.EnvName(a.New)), Deprecated: true}
		case gone[name].Name != "":
			out[i] = configFinding{Where: name, Message: gone[name].Text() + "; the variable is ignored", Problem: true}
		default:
			out[i] = configFinding{Where: name, Message: "no such key", Problem: true}
		}
	}
	return out
}

// overrider names what a resolved value comes from, for a message about a value it hides.
func overrider(res settings.Resolution) string {
	switch res.Source {
	case settings.SourceFlag:
		return "--" + res.Flag
	case settings.SourceEnv:
		return res.Env
	case settings.SourceLayer:
		return res.Layer
	}
	return "the default"
}

func sinceWords(v string) string {
	if v == "" {
		return ""
	}
	return " since " + v
}

// fixMessage says what --fix did, or with --dry-run would do, to one renamed key.
func fixMessage(old, new string, keep, dryRun bool) string {
	switch {
	case keep && dryRun:
		return fmt.Sprintf("%s would be copied as %s; the old name would stay", old, new)
	case keep:
		return fmt.Sprintf("copied %s as %s; the old name stays", old, new)
	case dryRun:
		return fmt.Sprintf("%s would be renamed to %s", old, new)
	}
	return fmt.Sprintf("renamed %s to %s", old, new)
}

package cmd

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// The messages of cobra for wrong arguments and flag groups. It has no error types for them.
var (
	argCountMessage     = regexp.MustCompile(`^(?:accepts|requires) (|at least |at most |between (\d+) and )(\d+) arg\(s\), (?:only )?received (\d+)$`)
	argUnwantedMessage  = regexp.MustCompile(`^unknown command (".*") for "[^"]*"$`)
	argInvalidMessage   = regexp.MustCompile(`^invalid argument (".*") for "[^"]*"$`)
	flagsTogetherWrong  = regexp.MustCompile(`^if any flags in the group \[[^\]]*\] are set none of the others can be; \[([^\]]*)\] were all set$`)
	flagsMissingMessage = regexp.MustCompile(`^required flag\(s\) (".*") not set$`)
)

// usageError rewords an error of cobra or pflag about how cmd was typed. Any other error is returned as it is.
func usageError(cmd *cobra.Command, err error) error {
	var needsValue *pflag.ValueRequiredError
	var badValue *pflag.InvalidValueError
	var unknown *pflag.NotExistError
	var notNumber *strconv.NumError
	switch {
	case errors.As(err, &needsValue):
		return fmt.Errorf("%s needs a value", typedFlag(needsValue.GetSpecifiedName(), needsValue.GetSpecifiedShortnames()))
	case errors.As(err, &badValue) && errors.As(badValue.Unwrap(), &notNumber):
		kind := "a number"
		switch badValue.GetFlag().Value.Type() {
		case "bool":
			kind = "true or false"
		case "int":
			kind = "a whole number"
		}
		return fmt.Errorf("invalid value %q for --%s: use %s", badValue.GetValue(), badValue.GetFlag().Name, kind)
	case errors.As(err, &badValue):
		return fmt.Errorf("invalid value %q for --%s: %w", badValue.GetValue(), badValue.GetFlag().Name, badValue.Unwrap())
	case errors.As(err, &unknown):
		return fmt.Errorf("unknown flag: %s", typedFlag(unknown.GetSpecifiedName(), unknown.GetSpecifiedShortnames()))
	}

	name := strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()+" ")
	said := err.Error()
	if m := argCountMessage.FindStringSubmatch(said); m != nil {
		n, _ := strconv.Atoi(m[3])
		takes := "takes " + strings.TrimSpace(m[1]+" "+utils.Count(n, "argument"))
		switch {
		case m[1] == "at least ":
			takes = "needs at least " + utils.Count(n, "argument")
		case m[2] != "":
			takes = fmt.Sprintf("takes %s to %s", m[2], utils.Count(n, "argument"))
		case m[1] == "at most ":
			takes = "takes at most " + utils.Count(n, "argument")
		}
		return withUsageLine(cmd, fmt.Sprintf("%s %s, got %s", name, takes, m[4]))
	}
	if m := argUnwantedMessage.FindStringSubmatch(said); m != nil && !cmd.HasSubCommands() {
		return withUsageLine(cmd, fmt.Sprintf("%s takes no argument, got %s", name, m[1]))
	}
	if m := argInvalidMessage.FindStringSubmatch(said); m != nil && len(cmd.ValidArgs) > 0 {
		return withUsageLine(cmd, fmt.Sprintf("%s is not one of %s", m[1], strings.Join(cmd.ValidArgs, ", ")))
	}
	if m := flagsTogetherWrong.FindStringSubmatch(said); m != nil {
		return fmt.Errorf("%s cannot be used together", listFlags(strings.Fields(m[1])))
	}
	if m := flagsMissingMessage.FindStringSubmatch(said); m != nil {
		return withUsageLine(cmd, fmt.Sprintf("%s needs %s", name, listFlags(strings.Split(strings.ReplaceAll(m[1], `"`, ""), ", "))))
	}
	return err
}

// withUsageLine adds the usage line of cmd under what is wrong.
func withUsageLine(cmd *cobra.Command, wrong string) error {
	line := " " + cmd.UseLine()
	if strings.Contains(line, "\n") {
		line = "\n  " + cmd.UseLine() // more than one line: they stand below each other
	}
	return fmt.Errorf("%s\nUsage:%s", wrong, line)
}

// typedFlag is a flag as it was typed: --name, or the first of the short ones.
func typedFlag(name, short string) string {
	if short == "" {
		return "--" + name
	}
	return "-" + name
}

// listFlags names flags as "--a and --b", or "--a, --b and --c".
func listFlags(names []string) string {
	for i := range names {
		names[i] = "--" + names[i]
	}
	last := len(names) - 1
	if last < 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

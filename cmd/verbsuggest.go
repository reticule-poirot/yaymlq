package cmd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/reticule-poirot/yaymlq/internal/query"
	"github.com/spf13/cobra"
)

// The root command reads a bare first argument as a path, so cobra's own
// "unknown command" suggestion never fires for a mistyped verb (#445). With
// its arguments the verb is too many args for a read; alone it is a path that
// misses. rootArgs and commandHint name the command that was probably meant
// in each case.

// rootArgs is the root command's argument check: at most a path and a file.
// Past that, a first argument close to a command is reported as that command
// mistyped.
func rootArgs(c *cobra.Command, args []string) error {
	if err := cobra.RangeArgs(0, 2)(c, args); err != nil {
		if verb, ok := nearestVerb(c, args[0]); ok {
			return usageErr(fmt.Errorf("unknown command %q; did you mean %q?", args[0], verb))
		}
		return usageErr(err)
	}
	return nil
}

// commandHint adds a command suggestion to a text-mode miss whose path is a
// bare word close to a command. A miss that already suggests a near key keeps
// that one suggestion only.
func commandHint(c *cobra.Command, err error, expr string) error {
	var nfe *query.NotFoundError
	if !errors.As(err, &nfe) {
		return err
	}
	verb, ok := nearestVerb(c, expr)
	if !ok {
		return err
	}
	if _, all, target, found := notFoundKeys(err, 0); found {
		if _, near := nearest(target, all); near {
			return err
		}
	}
	return fmt.Errorf("%w; did you mean the %q command?", err, verb)
}

// nearestVerb returns the command word is a likely typo of. Only a bare word
// qualifies: a dot, bracket, quote or wildcard means the word was written as
// a path.
func nearestVerb(c *cobra.Command, word string) (string, bool) {
	if word == "" || strings.ContainsAny(word, ".[]*\"'\\") {
		return "", false
	}
	var verbs []string
	for _, sub := range c.Root().Commands() {
		if sub.IsAvailableCommand() {
			verbs = append(verbs, sub.Name())
		}
	}
	return nearest(word, verbs)
}

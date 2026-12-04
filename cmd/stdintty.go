package cmd

import (
	"errors"
	"os"

	"github.com/spf13/cobra"
)

// refuseInteractiveStdin errors instead of letting a read block forever on a
// terminal stdin when no file argument was given. A misspelled invocation
// (set 'path=val' file, where the file lands in the path or value) otherwise
// falls back to stdin rather than failing on the argument count, and a TTY
// then hangs with no clue why.
//
// Only a real terminal is refused; test doubles set with SetIn are not
// character-device *os.Files, so tests are unaffected.
func refuseInteractiveStdin(c *cobra.Command) error {
	f, ok := c.InOrStdin().(*os.File)
	if !ok {
		return nil
	}
	fi, statErr := f.Stat()
	if statErr != nil {
		return nil //nolint:nilerr // can't tell; don't block a read that might be fine
	}
	if fi.Mode()&os.ModeCharDevice == 0 {
		return nil
	}
	return usageErr(errors.New("no input: stdin is a terminal, and no file argument was given, so nothing will ever arrive; pass a file argument or pipe input, e.g. `cat file.yaml | yaymlq ...`"))
}

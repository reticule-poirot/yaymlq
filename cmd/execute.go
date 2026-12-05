package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// silentExit makes the process exit with a specific code without printing an
// error message — used for the -e/--exit-status "no match" case.
type silentExit struct{ code int }

func (s silentExit) Error() string { return fmt.Sprintf("exit status %d", s.code) }

// errWouldChange is --check finding a file the edit would change: exit 5, the
// one code no other outcome uses, so a script can tell it from a miss (1).
// Its message is the list of files on stdout, already written.
var errWouldChange = silentExit{code: 5}

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	return exitCode(NewRootCommand().Execute(), os.Stderr)
}

// exitCode maps a command error to a process exit code, printing a message to
// errOut for anything that isn't a silent exit.
//
// 0 success, 1 no match / soft failure (-e, -q, validate; also the default
// for anything left unclassified), 2 the input YAML didn't parse, 3 a bad
// flag/argument/path/value, 4 a file or stream read/write failure, 5 --check
// found a file the edit would change.
func exitCode(err error, errOut io.Writer) int {
	if err == nil {
		return 0
	}
	var se silentExit
	if errors.As(err, &se) {
		return se.code
	}
	_, _ = fmt.Fprintln(errOut, "Error:", err)
	return codeFor(err)
}

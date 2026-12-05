package cmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// checkRun runs args and returns stdout and the exit code.
func checkRun(t *testing.T, stdin string, args ...string) (string, int) {
	t.Helper()
	stdout, _, err := executeSplit(t, stdin, args...)
	return stdout, exitCode(err, io.Discard)
}

func TestCheckReportsAFileThatWouldChange(t *testing.T) {
	f := writeInputs(t, "a: 1\n")
	out, code := checkRun(t, "", "set", "--check", ".a", "2", f[0])
	if code != 5 || out != f[0]+"\n" {
		t.Errorf("got %q, exit %d; want %q, exit 5", out, code, f[0]+"\n")
	}
	assertContents(t, f, "a: 1\n")
}

func TestCheckPassesAFileAlreadyInShape(t *testing.T) {
	f := writeInputs(t, "a: 1 # keep\n")
	out, code := checkRun(t, "", "set", "--check", ".a", "1", f[0])
	if code != 0 || out != "" {
		t.Errorf("got %q, exit %d; want no output, exit 0", out, code)
	}
}

func TestCheckWithDiffPrintsTheDiff(t *testing.T) {
	f := writeInputs(t, "a: 1\n")
	out, code := checkRun(t, "", "set", "--check", "--diff", ".a", "2", f[0])
	if code != 5 || !strings.Contains(out, "+++ "+f[0]) || !strings.Contains(out, "+a: 2") {
		t.Errorf("got %q, exit %d; want a diff, exit 5", out, code)
	}
	assertContents(t, f, "a: 1\n")
}

func TestCheckManyFilesNamesOnlyTheChanged(t *testing.T) {
	f := writeInputs(t, "a: 1\n", "a: 2\n", "a: 3\n")
	out, code := checkRun(t, "", "set", "--check", ".a", "2", f[0], f[1], f[2])
	if want := f[0] + "\n" + f[2] + "\n"; code != 5 || out != want {
		t.Errorf("got %q, exit %d; want %q, exit 5", out, code, want)
	}
	assertContents(t, f, "a: 1\n", "a: 2\n", "a: 3\n")
}

func TestCheckStdin(t *testing.T) {
	out, code := checkRun(t, "a: 1\n", "delete", "--check", ".a")
	if code != 5 || out != "stdin\n" {
		t.Errorf("got %q, exit %d; want %q, exit 5", out, code, "stdin\n")
	}
}

func TestCheckApply(t *testing.T) {
	f := writeInputs(t, "a: 1\n")
	script := filepath.Join(filepath.Dir(f[0]), "edits.txt")
	if err := os.WriteFile(script, []byte("set .b = 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := checkRun(t, "", "apply", "--check", "-f", script, f[0])
	if code != 5 || out != f[0]+"\n" {
		t.Errorf("got %q, exit %d; want %q, exit 5", out, code, f[0]+"\n")
	}
	assertContents(t, f, "a: 1\n")
}

// TestCheckFailureOutranksChange: a file that can't be edited is a failure,
// whatever the others would do, so its own exit code wins over 5.
func TestCheckFailureOutranksChange(t *testing.T) {
	f := writeInputs(t, "a: 1\nb: 2\n", "a: 3\n")
	_, code := checkRun(t, "", "delete", "--check", ".b", f[0], f[1])
	if code != 1 {
		t.Errorf("exit %d, want 1 (no match)", code)
	}
}

package cmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeInputs writes each of docs to its own file in a fresh directory and
// returns the paths, in order.
func writeInputs(t *testing.T, docs ...string) []string {
	t.Helper()
	dir := t.TempDir()
	paths := make([]string, len(docs))
	for i, d := range docs {
		paths[i] = filepath.Join(dir, string(rune('a'+i))+".yml")
		if err := os.WriteFile(paths[i], []byte(d), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

func TestMultiFileReadPrefixesEachResult(t *testing.T) {
	f := writeInputs(t, "a: 1\n", "a: 2\n")
	out, err := execute(t, "", ".a", f[0], f[1])
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if want := f[0] + ":1\n" + f[1] + ":2\n"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestMultiFileReadPrefixesEveryLineOfAValue(t *testing.T) {
	f := writeInputs(t, "m: {j: 1, k: 2}\n", "m: {j: 3}\n")
	out, err := execute(t, "", ".m", f[0], f[1])
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	want := f[0] + ":j: 1\n" + f[0] + ":k: 2\n" + f[1] + ":j: 3\n"
	if out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestWithFilenameOnOneFile(t *testing.T) {
	f := writeInputs(t, "a: 1\n")
	out, err := execute(t, "", "-H", ".a", f[0])
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if want := f[0] + ":1\n"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestWithFilenameOnStdin(t *testing.T) {
	out, err := execute(t, "a: 1\n", "-H", ".a")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if want := "stdin:1\n"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestNoFilenameOnManyFiles(t *testing.T) {
	f := writeInputs(t, "a: 1\n", "a: 2\n")
	out, err := execute(t, "", "--no-filename", ".a", f[0], f[1])
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if want := "1\n2\n"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestMultiFileJSONIsOneObjectPerResult(t *testing.T) {
	f := writeInputs(t, "a: {x: 1}\n", "a: 2\n")
	out, err := execute(t, "", "-o", "json", ".a", f[0], f[1])
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	want := `{"file":` + jsonString(f[0]) + `,"value":{"x":1}}` + "\n" +
		`{"file":` + jsonString(f[1]) + `,"value":2}` + "\n"
	if out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestMultiFilePathsJSONCarriesTheFile(t *testing.T) {
	f := writeInputs(t, "a: 1\n", "a: 2\n")
	out, err := execute(t, "", "--paths", "-o", "json", ".a", f[0], f[1])
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	want := `{"file":` + jsonString(f[0]) + `,"doc":0,"path":"a"}` + "\n" +
		`{"file":` + jsonString(f[1]) + `,"doc":0,"path":"a"}` + "\n"
	if out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestMultiFilePrint0PairsFileAndValue(t *testing.T) {
	f := writeInputs(t, "a: 1\n", "a: 2\n")
	out, err := execute(t, "", "-0", ".a", f[0], f[1])
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if want := f[0] + "\x001\x00" + f[1] + "\x002"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestMultiFileSkipsAFileWithoutThePath(t *testing.T) {
	f := writeInputs(t, "b: 1\n", "a: 2\n")
	out, err := execute(t, "", ".a", f[0], f[1])
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if want := f[1] + ":2\n"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestMultiFileNoMatchAnywhereExitsOne(t *testing.T) {
	f := writeInputs(t, "b: 1\n", "c: 2\n")
	_, err := execute(t, "", ".a", f[0], f[1])
	if code := exitCode(err, io.Discard); code != 1 {
		t.Fatalf("exit %d (%v), want 1", code, err)
	}
}

func TestMultiFileFailureKeepsGoing(t *testing.T) {
	f := writeInputs(t, "a: [1\n", "a: 2\n")
	missing := filepath.Join(filepath.Dir(f[0]), "missing.yml")
	for _, tc := range []struct {
		name  string
		files []string
		code  int
	}{
		{"unreadable file", []string{missing, f[1]}, 4},
		{"unparseable file", []string{f[0], f[1]}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := executeSplit(t, "", append([]string{".a"}, tc.files...)...)
			if code := exitCode(err, io.Discard); code != tc.code {
				t.Fatalf("exit %d (%v), want %d", code, err, tc.code)
			}
			if want := f[1] + ":2\n"; stdout != want {
				t.Errorf("stdout %q, want %q", stdout, want)
			}
			if !strings.HasPrefix(stderr, tc.files[0]+": ") {
				t.Errorf("stderr %q does not start with the failing file's name", stderr)
			}
		})
	}
}

func TestMultiFileJSONErrorNamesTheFile(t *testing.T) {
	f := writeInputs(t, "a: [1\n", "a: 2\n")
	_, stderr, err := executeSplit(t, "", "-o", "json", ".a", f[0], f[1])
	if code := exitCode(err, io.Discard); code != 2 {
		t.Fatalf("exit %d (%v), want 2", code, err)
	}
	if !strings.Contains(stderr, `"file":`+jsonString(f[0])) || !strings.Contains(stderr, `"kind":"parse"`) {
		t.Errorf("stderr %q is not a parse error object naming %s", stderr, f[0])
	}
}

func TestMultiFileQuietSucceedsOnAnyMatch(t *testing.T) {
	f := writeInputs(t, "a: 2\n")
	missing := filepath.Join(filepath.Dir(f[0]), "missing.yml")
	// The missing file is still reported on stderr, as grep -q reports one.
	stdout, _, err := executeSplit(t, "", "-q", ".a", missing, f[0])
	if err != nil || stdout != "" {
		t.Errorf("got %q, %v; want no output and exit 0", stdout, err)
	}
}

func TestMultiFileStdinOnlyOnce(t *testing.T) {
	_, err := execute(t, "a: 1\n", ".a", "-", "-")
	if code := exitCode(err, io.Discard); code != 3 {
		t.Fatalf("exit %d (%v), want 3", code, err)
	}
}

func TestMultiFileInspectVerbs(t *testing.T) {
	f := writeInputs(t, "m: {j: 1, k: 2}\n", "m: {j: 3}\n")
	for _, tc := range []struct {
		verb, want string
	}{
		{"keys", f[0] + ":j\n" + f[0] + ":k\n" + f[1] + ":j\n"},
		{"len", f[0] + ":2\n" + f[1] + ":1\n"},
		{"type", f[0] + ":object\n" + f[1] + ":object\n"},
	} {
		out, err := execute(t, "", tc.verb, ".m", f[0], f[1])
		if err != nil {
			t.Fatalf("%s: %v", tc.verb, err)
		}
		if out != tc.want {
			t.Errorf("%s: got %q, want %q", tc.verb, out, tc.want)
		}
	}
}

func jsonString(s string) string {
	return `"` + strings.ReplaceAll(s, `\`, `\\`) + `"`
}

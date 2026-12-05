package cmd

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// assertContents fails unless each file in paths holds the matching want.
func assertContents(t *testing.T, paths []string, want ...string) {
	t.Helper()
	for i, p := range paths {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want[i] {
			t.Errorf("%s: got %q, want %q", filepath.Base(p), got, want[i])
		}
	}
}

func TestMultiFileEditWritesEveryFile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		in     [2]string
		wantA  string
		wantB  string
		script string
	}{
		{"set", []string{"set", "-i", ".a", "9"}, [2]string{"a: 1\n", "a: 2 # keep\n"}, "a: 9\n", "a: 9 # keep\n", ""},
		{"append", []string{"append", "-i", ".l", "z"}, [2]string{"l: [x]\n", "l:\n  - y\n"}, "l: [x, z]\n", "l:\n  - y\n  - z\n", ""},
		{"delete", []string{"delete", "-i", ".b"}, [2]string{"a: 1\nb: 2\n", "b: 3\nc: 4\n"}, "a: 1\n", "c: 4\n", ""},
		{"rename", []string{"rename", "-i", ".a", "z"}, [2]string{"a: 1\n", "a: 2\n"}, "z: 1\n", "z: 2\n", ""},
		{"apply", []string{"apply", "-i", "-f"}, [2]string{"a: 1\n", "a: 2\n"}, "a: 1\nb: 0\n", "a: 2\nb: 0\n", "set .b = 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := writeInputs(t, tc.in[0], tc.in[1])
			args := tc.args
			if tc.script != "" {
				script := filepath.Join(filepath.Dir(f[0]), "edits.txt")
				if err := os.WriteFile(script, []byte(tc.script), 0o600); err != nil {
					t.Fatal(err)
				}
				args = append(args, script)
			}
			out, err := execute(t, "", append(args, f...)...)
			if err != nil {
				t.Fatalf("execute: %v (%s)", err, out)
			}
			if out != "" {
				t.Errorf("stdout %q, want nothing", out)
			}
			assertContents(t, f, tc.wantA, tc.wantB)
		})
	}
}

// TestMultiFileEditWritesNothingOnAnyFailure: every file is edited in memory
// first, and one that fails leaves all of them as they were.
func TestMultiFileEditWritesNothingOnAnyFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   [2]string
		args []string
		code int
	}{
		{"path missing in one file", [2]string{"a: 1\nb: 2\n", "a: 3\n"}, []string{"delete", "-i", ".b"}, 1},
		{"one file does not parse", [2]string{"a: 1\n", "a: [1\n"}, []string{"set", "-i", ".a", "9"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := writeInputs(t, tc.in[0], tc.in[1])
			stdout, stderr, err := executeSplit(t, "", append(tc.args, f...)...)
			if code := exitCode(err, io.Discard); code != tc.code {
				t.Fatalf("exit %d (%v), want %d", code, err, tc.code)
			}
			if stdout != "" {
				t.Errorf("stdout %q, want nothing", stdout)
			}
			if !strings.HasPrefix(stderr, f[1]+": ") {
				t.Errorf("stderr %q does not start with the failing file's name", stderr)
			}
			assertContents(t, f, tc.in[0], tc.in[1])
		})
	}
}

func TestMultiFileEditMissingFileWritesNothing(t *testing.T) {
	f := writeInputs(t, "a: 1\n")
	missing := filepath.Join(filepath.Dir(f[0]), "missing.yml")
	_, err := execute(t, "", "set", "-i", ".a", "9", f[0], missing)
	if code := exitCode(err, io.Discard); code != 4 {
		t.Fatalf("exit %d (%v), want 4", code, err)
	}
	assertContents(t, f, "a: 1\n")
}

func TestMultiFileEditDiffShowsEachFile(t *testing.T) {
	f := writeInputs(t, "a: 1\n", "a: 2\n")
	out, err := execute(t, "", "set", "--diff", ".a", "9", f[0], f[1])
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	// Each file's name heads its own diff, on its --- and +++ lines (with an
	// a/ and b/ prefix where the name isn't absolute in the Unix sense, as a
	// C:\ path isn't).
	for _, name := range f {
		if n := strings.Count(out, name); n != 2 {
			t.Errorf("diff %q names %s %d times, want 2", out, name, n)
		}
	}
	if n := strings.Count(out, "+a: 9"); n != 2 {
		t.Errorf("diff %q has %d changed lines, want 2", out, n)
	}
	assertContents(t, f, "a: 1\n", "a: 2\n")
}

func TestMultiFileEditShowDiffWritesAndReports(t *testing.T) {
	f := writeInputs(t, "a: 1\n", "a: 2\n")
	out, err := execute(t, "", "set", "-i", "--show-diff", ".a", "9", f[0], f[1])
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !strings.Contains(out, f[0]) || !strings.Contains(out, f[1]) {
		t.Errorf("diff %q does not cover both files", out)
	}
	assertContents(t, f, "a: 9\n", "a: 9\n")
}

func TestMultiFileEditRefusals(t *testing.T) {
	f := writeInputs(t, "a: 1\n", "a: 2\n")
	link := filepath.Join(filepath.Dir(f[0]), "link.yml")
	if err := os.Symlink(f[0], link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"several files to stdout", []string{"set", ".a", "9", f[0], f[1]}},
		{"stdin among the files", []string{"set", "-i", ".a", "9", f[0], "-"}},
		{"the same file twice", []string{"set", "-i", ".a", "9", f[0], f[1], f[0]}},
		{"the same file through a link", []string{"set", "-i", ".a", "9", f[0], link}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := execute(t, "a: 1\n", tc.args...)
			if code := exitCode(err, io.Discard); code != 3 {
				t.Fatalf("exit %d (%v), want 3", code, err)
			}
			assertContents(t, f, "a: 1\n", "a: 2\n")
		})
	}
}

// TestMultiFileEditWriteFailureNamesWhatWasWritten: once every file has been
// edited in memory, a write can still fail, and the files written before it
// can't be taken back, so the error names them.
func TestMultiFileEditWriteFailureNamesWhatWasWritten(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a directory's mode bits don't stop a file being created in it on Windows")
	}
	f := writeInputs(t, "a: 1\n")
	locked := t.TempDir()
	second := filepath.Join(locked, "b.yml")
	if err := os.WriteFile(second, []byte("a: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Readable but not writable: the edit succeeds, the atomic write's temp
	// file can't be created.
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	_, err := execute(t, "", "set", "-i", ".a", "9", f[0], second)
	if code := exitCode(err, io.Discard); code != 4 {
		t.Fatalf("exit %d (%v), want 4", code, err)
	}
	if msg := err.Error(); !strings.HasPrefix(msg, second+": ") || !strings.Contains(msg, "already written: "+f[0]) {
		t.Errorf("error %q does not name the failed file and the one already written", msg)
	}
	assertContents(t, []string{f[0], second}, "a: 9\n", "a: 2\n")
}

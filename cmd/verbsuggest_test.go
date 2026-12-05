package cmd

import (
	"io"
	"strings"
	"testing"
)

// TestMistypedVerbSuggestsTheCommand is #445. The root command reads a bare
// first argument as a path, so cobra never says "unknown command" for a
// mistyped verb: with its arguments it is too many args, and alone it is a
// path that misses. Both now name the command that was probably meant.
func TestMistypedVerbSuggestsTheCommand(t *testing.T) {
	in := "a: 1\nimage: x\n"
	for _, tc := range []struct {
		name     string
		args     []string
		wantCode int
		want     string // in the error message; "" means no command hint
	}{
		{"verb with its args", []string{"sett", ".a", "2"}, 3, `unknown command "sett"; did you mean "set"?`},
		{"verb in another case", []string{"SET", ".a", "2"}, 3, `unknown command "SET"; did you mean "set"?`},
		// Two files to read since #472: neither exists.
		{"far from any verb, more than one file", []string{"frobnicate", ".a", "2"}, 4, ""},
		{"verb alone, read as a path", []string{"vaildate"}, 1, `did you mean the "validate" command?`},
		{"far from any verb, read as a path", []string{"frobnicate"}, 1, ""},
		{"dotted path near a verb", []string{".sett"}, 1, ""},
		{"nested path near a verb", []string{"a.sett"}, 1, ""},
		{"near key wins over near verb", []string{"imag"}, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := execute(t, in, tc.args...)
			if err == nil {
				t.Fatalf("%v: got no error", tc.args)
			}
			if code := exitCode(err, io.Discard); code != tc.wantCode {
				t.Errorf("%v: got exit %d, want %d (%v)", tc.args, code, tc.wantCode, err)
			}
			msg := err.Error()
			if tc.want == "" {
				if strings.Contains(msg, "command") {
					t.Errorf("%v: got %q, want no command hint", tc.args, msg)
				}
				return
			}
			if !strings.Contains(msg, tc.want) {
				t.Errorf("%v: got %q, want it to contain %q", tc.args, msg, tc.want)
			}
		})
	}
}

// TestCommandHintOnlyInTextMode: under -o json a miss stays the same object,
// with no command hint added to its error text.
func TestCommandHintOnlyInTextMode(t *testing.T) {
	got, err := execute(t, "a: 1\n", "-o", "json", "vaildate")
	if err == nil {
		t.Fatal("got no error")
	}
	if code := codeFor(err); code != 1 {
		t.Errorf("got exit %d, want 1", code)
	}
	if strings.Contains(got, "command") {
		t.Errorf("got %q, want no command hint under -o json", got)
	}
}

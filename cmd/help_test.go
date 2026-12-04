package cmd

import (
	"strings"
	"testing"
)

// TestHelpOmitsBoolValueSuffix is #444: pflag v1.1.0 prints every bool flag
// as --name[=true|false], which crowds the help of every command. A bool flag
// is set by naming it, so help names it alone, as it did with pflag v1.0.10.
func TestHelpOmitsBoolValueSuffix(t *testing.T) {
	cmds := NewRootCommand().Commands()
	names := make([]string, 1, 1+len(cmds))
	for _, c := range cmds {
		names = append(names, c.Name())
	}
	for _, name := range names {
		args := []string{"--help"}
		if name != "" {
			args = []string{name, "--help"}
		}
		got, err := execute(t, "", args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if strings.Contains(got, "[=true|false]") {
			t.Errorf("%v: help shows [=true|false]:\n%s", args, got)
		}
	}
}

// TestHelpShowsMaxBytesInMiB is the other half of #444: help shows the
// --max-bytes default as 64 MiB, not 67108864, while schema keeps the
// number for scripts.
func TestHelpShowsMaxBytesInMiB(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"set", "--help"}, {"validate", "--help"}} {
		got, err := execute(t, "", args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(got, "(default 64 MiB)") || strings.Contains(got, "67108864") {
			t.Errorf("%v: got --max-bytes help without (default 64 MiB):\n%s", args, got)
		}
	}
	got, err := execute(t, "", "schema")
	if err != nil {
		t.Fatalf("schema: %v", err)
	}
	if !strings.Contains(got, `"default": "67108864"`) {
		t.Errorf("schema: got no \"default\": \"67108864\" for --max-bytes:\n%s", got)
	}
}

// TestBoolFlagTakesExplicitValue checks that hiding the suffix in help leaves
// parsing alone: a bool flag still accepts =false and =true.
func TestBoolFlagTakesExplicitValue(t *testing.T) {
	in := "a: 1\n"
	for _, tc := range []struct {
		flag string
		want string
	}{
		{"--string=true", "a: \"2\"\n"},
		{"--string=false", "a: 2\n"},
		{"--string", "a: \"2\"\n"},
	} {
		got, err := execute(t, in, "set", tc.flag, ".a", "2")
		if err != nil {
			t.Fatalf("set %s: %v", tc.flag, err)
		}
		if got != tc.want {
			t.Errorf("set %s: got %q, want %q", tc.flag, got, tc.want)
		}
	}
}

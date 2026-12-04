package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEditKeepsAQuotedScalarsEscaping is #252's literal-tab row, which is one
// case of a wider fact: yaml.v4 decodes a double-quoted scalar to its text and
// re-escapes that text its own way, so every escape the author chose is
// rewritten. None of these changes a value.
func TestEditKeepsAQuotedScalarsEscaping(t *testing.T) {
	cases := []struct{ name, in string }{
		{"literal tab", "a: \"col1\tcol2\"\nafter: 1\n"},
		{"escaped non-ascii", `a: "caf\u00e9"` + "\nafter: 1\n"},
		{"hex escape", `a: "\x41"` + "\nafter: 1\n"},
		{"several escapes", `a: "\u0041\u0042"` + "\nafter: 1\n"},
		{"escaped nbsp", `a: "\u00a0gap"` + "\nafter: 1\n"},
		{"in a key", `"caf\u00e9": 1` + "\nafter: 1\n"},
		{"in a flow collection", `m: ["caf\u00e9", 2]` + "\nafter: 1\n"},
		{"behind a tag", `a: !!str "caf\u00e9"` + "\nafter: 1\n"},
		{"behind an anchor", `a: &x "caf\u00e9"` + "\nafter: 1\n"},
		{"in a sequence", `s:` + "\n" + `  - "caf\u00e9"` + "\nafter: 1\n"},
		{"with a trailing comment", `a: "caf\u00e9" # note` + "\nafter: 1\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := strings.Replace(tc.in, "after: 1", "after: 2", 1)
			got, err := execute(t, tc.in, "set", ".after", "2")
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			if got != want {
				t.Errorf("an edit to .after re-escaped the scalar\n--- got\n%q\n--- want\n%q", got, want)
			}
		})
	}
}

// TestEditKeepsAQuotedScalarsValue is the half that matters more than the
// spelling: whatever the restore does to the text, the value a reader gets back
// is the value that was there.
func TestEditKeepsAQuotedScalarsValue(t *testing.T) {
	for _, in := range []string{
		"a: \"col1\tcol2\"\nafter: 1\n",
		`a: "caf\u00e9"` + "\nafter: 1\n",
		`a: "\x41"` + "\nafter: 1\n",
	} {
		before, err := execute(t, in, "-o", "json", ".a")
		if err != nil {
			t.Fatalf("read before: %v", err)
		}
		edited, err := execute(t, in, "set", ".after", "2")
		if err != nil {
			t.Fatalf("edit: %v", err)
		}
		after, err := execute(t, edited, "-o", "json", ".a")
		if err != nil {
			t.Fatalf("read after %q: %v", edited, err)
		}
		if before != after {
			t.Errorf("editing .after changed .a in %q\n before %s  after %s", in, before, after)
		}
	}
}

// TestEditLeavesAnAlreadyCanonicalScalarAlone is the gate that keeps this fixup
// off the scalars it has nothing to say about: a scalar the source spelled the
// encoder's way is never recorded, so the overwhelming majority of a document's
// scalars never go near the stand-in marker.
func TestEditLeavesAnAlreadyCanonicalScalarAlone(t *testing.T) {
	cases := []struct{ name, in string }{
		{"plain", "a: 1.0\nafter: 1\n"},
		{"single quoted", "a: 'it''s'\nafter: 1\n"},
		{"double quoted, no escapes", `a: "plain"` + "\nafter: 1\n"},
		{"escape yaml.v4 writes too", `a: "line\nbreak"` + "\nafter: 1\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := strings.Replace(tc.in, "after: 1", "after: 2", 1)
			got, err := execute(t, tc.in, "set", ".after", "2")
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			if got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// TestEditingAQuotedScalarItselfRewritesIt is the rule the rest of the layer
// follows: the scalar the edit replaced is the caller's, spelled the way the
// encoder spells the caller's value. Only the quotes carry over (#446), not
// the escapes the old text was written with.
func TestEditingAQuotedScalarItselfRewritesIt(t *testing.T) {
	got, err := execute(t, `a: "caf\u00e9"`+"\nb: 1\n", "set", "--string", ".a", "x")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if want := "a: \"x\"\nb: 1\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestEditKeepsAQuotedScalarUnderCRLF checks the restore lands before the line
// endings are reapplied.
func TestEditKeepsAQuotedScalarUnderCRLF(t *testing.T) {
	in := "a: \"col1\tcol2\"\r\nafter: 1\r\n"
	want := "a: \"col1\tcol2\"\r\nafter: 2\r\n"
	got, err := execute(t, in, "set", ".after", "2")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestEditInPlaceIsIdempotentWithAQuotedScalar is the property the re-escaping
// costs: the second run of the same edit has a different file to work on.
func TestEditInPlaceIsIdempotentWithAQuotedScalar(t *testing.T) {
	in := `a: "caf\u00e9"` + "\nb: \"col1\tcol2\"\nafter: 1\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	if err := os.WriteFile(path, []byte(in), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	for i := range 2 {
		if _, err := execute(t, "", "set", "-i", ".after", "2", path); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	want := strings.Replace(in, "after: 1", "after: 2", 1)
	if string(got) != want {
		t.Errorf("two runs of the same edit\n--- got\n%q\n--- want\n%q", string(got), want)
	}
}

// TestEditKeepsALongQuotedKeyParseable covers a recorded key whose source
// spelling is long. The encoder picks a key's form by length — implicit up to
// 128 bytes, `? ` past it — and it was picking for the short marker, so the
// spelling spliced back over 1024 characters made an implicit key YAML does
// not allow, and the edited file stopped parsing (#279).
func TestEditKeepsALongQuotedKeyParseable(t *testing.T) {
	a := func(n int) string { return strings.Repeat("a", n) }
	for _, tc := range []struct {
		name, in string
	}{
		{"at the limit", "? \"" + a(1018) + `\x41"` + "\n: 1\nb: 1\n"},
		{"past the limit", "? \"" + a(1019) + `\x41"` + "\n: 1\nb: 1\n"},
		{"a short value spelled long", "? \"" + strings.Repeat(`\U00000041`, 110) + "\"\n: 1\nb: 1\n"},
		{"anchored", "? &k \"" + a(1019) + `\x41"` + "\n: 1\nb: 1\n"},
		{"single-quoted", "? '" + a(1030) + "\tx'\n: 1\nb: 1\n"},
		{"in a sequence", "s:\n  - ? \"" + a(1030) + `\x41"` + "\n    : 1\nb: 1\n"},
		{"past the encoder's own threshold", "? \"" + a(148) + `\x41"` + "\n: 1\nb: 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := execute(t, tc.in, "set", ".b", "2")
			if err != nil {
				t.Fatalf("set: %v", err)
			}
			if want := strings.Replace(tc.in, "b: 1", "b: 2", 1); got != want {
				t.Errorf("got\n%.200q\nwant\n%.200q", got, want)
			}
		})
	}
}

// TestEditKeepsALongQuotedKeyInFlowParseable is the same in a flow mapping the
// flow fixup declines — an anchor below it — where the key's marker is written
// by the encoder in flow context. The flow layout is the encoder's, so this
// asserts the value, not the bytes.
func TestEditKeepsALongQuotedKeyInFlowParseable(t *testing.T) {
	in := "x: {? \"" + strings.Repeat("a", 1030) + `\x41"` + " : 1, y: &a 1}\nz: *a\nb: 1\n"
	before, err := execute(t, in, "-o", "json", ".x")
	if err != nil {
		t.Fatalf("read before: %v", err)
	}
	edited, err := execute(t, in, "set", ".b", "2")
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	after, err := execute(t, edited, "-o", "json", ".x")
	if err != nil {
		t.Fatalf("the edited document no longer parses: %v", err)
	}
	if before != after {
		t.Error("editing .b changed .x")
	}
}

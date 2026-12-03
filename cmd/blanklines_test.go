package cmd

import (
	"strings"
	"testing"
)

func TestEditPreservesBlankLines(t *testing.T) {
	in := "version: \"3.9\"\n\nservices:\n  web:\n    image: nginx:1.27\n\n    ports:\n      - \"80:80\"\n\nvolumes:\n  data: {}\n"

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"set", []string{"set", ".services.web.image", "nginx:1.28"}},
		{"append", []string{"append", ".services.web.ports", "9090"}},
		{"delete", []string{"delete", ".volumes.data"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := execute(t, in, tc.args...)
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			if strings.Count(got, "\n\n") != 3 {
				t.Fatalf("got:\n%s\nwant 3 blank lines preserved", got)
			}
		})
	}
}

func TestEditPreservesBlankLinesAcrossMultipleDocuments(t *testing.T) {
	// Lines are split once for the whole stream (#71), so each document's
	// blank lines are found by stream-wide, not per-document, line numbers.
	// applyEdit re-encodes every document in the stream regardless of which
	// one --doc targets, so editing just the first still exercises both
	// documents' blank-line markers.
	in := "a: 1\n\nb: 2\n---\nc: 3\n\nd: 4\n"
	got, err := execute(t, in, "set", ".a", "9")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if strings.Count(got, "\n\n") != 2 {
		t.Fatalf("got:\n%s\nwant one blank line preserved per document", got)
	}
	if !strings.Contains(got, "a: 9\n\nb: 2") || !strings.Contains(got, "c: 3\n\nd: 4") {
		t.Fatalf("blank line not attached to the right node in each document, got:\n%s", got)
	}
}

// TestPreserveBlankLinesScalesLinearlyWithDocumentCount guards #71:
// applyEdit used to make a full-input scan once per document instead of
// once total, making a multi-document edit O(documents × input size).
//
// It asserts on growth, not on elapsed time: a fixed 2s bound flaked on a
// busy CI runner under -race at about 7× its local time (#409). Linear work
// grows about 4× from n to 4n and #71's bug about 16×, so 8 splits the two
// with room on both sides.
func TestPreserveBlankLinesScalesLinearlyWithDocumentCount(t *testing.T) {
	const n = 1000
	ratio := growthRatio(t, n, func(docs int) {
		in := strings.Repeat("---\na: 1\n", docs)
		if _, err := execute(t, in, "set", ".a", "2"); err != nil {
			t.Fatalf("execute: %v", err)
		}
	})
	if ratio > 8 {
		t.Fatalf("editing %d documents took %.1f× as long as %d, want about 4× (linear) — looks like the quadratic bug is back", 4*n, ratio, n)
	}
}

func TestEditBlankLinesHaveNoTrailingWhitespace(t *testing.T) {
	// The blank line inside an indented mapping must stay empty, not padded
	// to the indentation around it.
	in := "a:\n  b: 1\n\n  c: 2\n"
	got, err := execute(t, in, "set", ".a.b", "9")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	for _, line := range strings.Split(got, "\n") {
		if line != "" && strings.TrimSpace(line) == "" {
			t.Fatalf("blank line has trailing whitespace %q in:\n%s", line, got)
		}
	}
}

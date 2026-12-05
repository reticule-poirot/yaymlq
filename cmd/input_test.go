package cmd

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"
)

func TestReadCappedExactlyAtLimit(t *testing.T) {
	data, err := readCapped(strings.NewReader("12345"), 5)
	if err != nil {
		t.Fatalf("readCapped: %v", err)
	}
	if string(data) != "12345" {
		t.Fatalf("got %q", data)
	}
}

func TestReadCappedOneOverLimit(t *testing.T) {
	_, err := readCapped(strings.NewReader("123456"), 5)
	if err == nil || !errors.Is(err, errInputTooLarge) {
		t.Fatalf("got %v, want errInputTooLarge", err)
	}
}

func TestReadCappedUnderLimit(t *testing.T) {
	data, err := readCapped(strings.NewReader("12"), 5)
	if err != nil {
		t.Fatalf("readCapped: %v", err)
	}
	if string(data) != "12" {
		t.Fatalf("got %q", data)
	}
}

func TestReadCappedZeroIsUnlimited(t *testing.T) {
	big := strings.Repeat("x", 1<<20)
	data, err := readCapped(strings.NewReader(big), 0)
	if err != nil {
		t.Fatalf("readCapped: %v", err)
	}
	if len(data) != len(big) {
		t.Fatalf("got %d bytes, want %d", len(data), len(big))
	}
}

func TestReadCappedNegativeIsUsageError(t *testing.T) {
	_, err := readCapped(strings.NewReader("x"), -1)
	if got := exitCode(err, io.Discard); got != 3 {
		t.Fatalf("got %d (%v), want exit 3 (usage)", got, err)
	}
}

// TestReadCappedMaxInt64DoesNotOverflow guards #74: limit+1 used to wrap to
// math.MinInt64 at exactly math.MaxInt64, silently returning an empty
// buffer with no error instead of reading the real input.
func TestReadCappedMaxInt64DoesNotOverflow(t *testing.T) {
	data, err := readCapped(strings.NewReader("hello"), math.MaxInt64)
	if err != nil {
		t.Fatalf("readCapped: %v", err)
	}
	if string(data) != "hello" {
		t.Fatalf("got %q, want the real input — the old bug silently returned empty", data)
	}
}

func TestValidateDocSelectionAllDocsWithoutExplicitDocIsFine(t *testing.T) {
	// --all-docs alone (--doc left at its default of 0, never explicitly
	// set) must not trip the conflict check.
	if _, err := execute(t, doc, "--all-docs", "meta.name"); err != nil {
		t.Fatalf("execute: %v", err)
	}
}

// TestWideMappingScalesLinearly guards the duplicate-key check: yaml.v4's own
// compares every pair of keys in a mapping, so one wide mapping cost
// O(keys²) to read or edit. rejectEqualKeys does the same job with a map.
// The growth bound is the one TestPreserveBlankLinesScalesLinearlyWithDocumentCount
// explains: linear is about 4×, quadratic about 16×.
func TestWideMappingScalesLinearly(t *testing.T) {
	const n = 2000
	wide := func(keys int) string {
		var b strings.Builder
		for i := range keys {
			fmt.Fprintf(&b, "k%d: %d\n", i, i)
		}
		return b.String()
	}
	for _, args := range [][]string{{".k0"}, {"set", ".k0", "x"}} {
		t.Run(args[0], func(t *testing.T) {
			ratio := growthRatio(t, n, func(keys int) {
				if _, err := execute(t, wide(keys), args...); err != nil {
					t.Fatalf("execute: %v", err)
				}
			})
			if ratio > 8 {
				t.Fatalf("%v on %d keys took %.1f× as long as on %d, want about 4× (linear)", args, 4*n, ratio, n)
			}
		})
	}
}

// TestSameTextKeysStillRefused: with yaml.v4's own duplicate-key check off
// (#472), rejectEqualKeys has to refuse what that check did — two keys
// spelled the same even where they decode to different values, and a second
// merge key — on both a read and an edit.
func TestSameTextKeysStillRefused(t *testing.T) {
	for _, src := range []string{
		"\"1\": a\n1: b\n",
		"!!str x: a\nx: b\n",
		"b: &b {x: 1}\nc:\n  <<: *b\n  <<: *b\n",
		"a: 1\nb: 2\na: 3\n",
	} {
		assertRefusedAsParse(t, src, "already defined")
	}
}

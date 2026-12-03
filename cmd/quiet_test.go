package cmd

import (
	"errors"
	"testing"
)

func TestExecuteQuietHit(t *testing.T) {
	out, err := execute(t, doc, "-q", "meta.name")
	if err != nil {
		t.Fatalf("got %v, want nil error on match", err)
	}
	if out != "" {
		t.Fatalf("got %q, want no output", out)
	}
}

func TestExecuteQuietMiss(t *testing.T) {
	out, err := execute(t, doc, "-q", "meta.missing")
	if out != "" {
		t.Fatalf("got %q, want no output", out)
	}
	var se silentExit
	if !errors.As(err, &se) || se.code != 1 {
		t.Fatalf("got %v, want silentExit{1}", err)
	}
}

func TestExecuteQuietWildcardHit(t *testing.T) {
	// A wildcard path with at least one match counts as a hit even though
	// most branches miss.
	if _, err := execute(t, doc, "-q", "items[].id"); err != nil {
		t.Fatalf("got %v, want nil error", err)
	}
}

func TestExecuteQuietSuppressesOutputFormat(t *testing.T) {
	// -q wins over -o / --raw: no output either way.
	out, err := execute(t, doc, "-q", "-o", "json", "meta.name")
	if err != nil {
		t.Fatalf("got %v, want nil error", err)
	}
	if out != "" {
		t.Fatalf("got %q, want no output", out)
	}
}

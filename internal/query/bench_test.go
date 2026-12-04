package query_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/reticule-poirot/yaymlq/internal/query"
	"go.yaml.in/yaml/v4"
)

// BenchmarkRun times a lookup and a wildcard over a 500-service mapping.
// The scaling tests catch work that grows faster than the input; these catch
// a constant slowdown. Compare a branch with main using benchstat; see
// make bench.
func BenchmarkRun(b *testing.B) {
	var doc any
	if err := yaml.Unmarshal([]byte(benchServices(500)), &doc); err != nil {
		b.Fatalf("unmarshal: %v", err)
	}
	for _, expr := range []string{
		".services.svc250.ports[0]",
		".services.*.image",
	} {
		b.Run(expr, func(b *testing.B) {
			for b.Loop() {
				if _, err := query.Run(doc, expr); err != nil {
					b.Fatalf("Run(%q): %v", expr, err)
				}
			}
		})
	}
}

// benchServices returns a compose-like file with n services.
func benchServices(n int) string {
	var sb strings.Builder
	sb.WriteString("services:\n")
	for i := range n {
		fmt.Fprintf(&sb, "  svc%d:\n    image: app:%d\n    ports:\n      - \"%d:80\"\n", i, i, 8000+i)
	}
	return sb.String()
}

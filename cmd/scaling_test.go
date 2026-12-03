package cmd

import (
	"math"
	"testing"
	"time"
)

// growthRatio reports how much longer run takes at 4n than at n: about 4
// for linear work and about 16 for quadratic. A guard against a quadratic
// regression asserts on this ratio, not on one wall-clock reading against a
// fixed bound. The runner's speed, -race and coverage instrumentation slow
// both sizes alike and cancel out, where a fixed bound measures the runner
// and flakes on a slow or busy one.
//
// run is called once at n first, as a warm-up, so one-time costs (command
// setup, lazily compiled regexps) don't land in the n timing and make the
// ratio look better than it is. Each size then keeps the best of three
// runs, which drops a GC pause or a scheduler stall.
func growthRatio(t *testing.T, n int, run func(n int)) float64 {
	t.Helper()
	run(n)
	best := func(n int) time.Duration {
		b := time.Duration(math.MaxInt64)
		for range 3 {
			start := time.Now()
			run(n)
			b = min(b, time.Since(start))
		}
		return max(b, time.Nanosecond)
	}
	small := best(n)
	return float64(best(4*n)) / float64(small)
}

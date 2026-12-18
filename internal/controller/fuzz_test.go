package controller

import (
	"math"
	"testing"

	"github.com/tuna-os/hive-operator/internal/usage"
)

func FuzzDecodeSample(f *testing.F) {
	for _, s := range []string{
		"1700000000 slot0 42.5 1700003600",
		"1700000000 slot1 10 -",
		"1700000000 credits 50 - 500 1000",
		"",
		"1 a b c",
		"1 a NaN -",
		"1 a Inf - NaN Inf",
		"1 a 1 - 1e999 1e999",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		s, ok := decodeSample("p", line)
		if !ok {
			return
		}
		for name, v := range map[string]float64{"pct": s.Pct, "used": s.Used, "limit": s.Limit} {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				t.Fatalf("%s is %v for %q", name, v, line)
			}
		}
		// A decoded sample must survive the round trip the status field makes.
		again, ok := decodeSample("p", encodeSample(s))
		if !ok || again != (usage.PaceSample)(s) {
			t.Fatalf("round trip of %q: %+v -> %+v ok=%v", line, s, again, ok)
		}
	})
}

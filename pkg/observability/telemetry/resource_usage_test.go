package telemetry

import (
	"math"
	"testing"
)

func TestParseCPUCoresPreservesSubMillicoreUsage(t *testing.T) {
	var total float64
	for _, raw := range []string{"100000n", "100000n"} {
		value, ok := parseCPUCores(raw)
		if !ok {
			t.Fatalf("parseCPUCores(%q) failed", raw)
		}
		total += value
	}
	if math.Abs(total-0.0002) > 1e-12 {
		t.Fatalf("sum = %.12f cores, want 0.0002", total)
	}
}

func TestParseCPUCoresRejectsInvalidQuantity(t *testing.T) {
	if value, ok := parseCPUCores("not-a-quantity"); ok || value != 0 {
		t.Fatalf("parseCPUCores(invalid) = (%f, %t), want (0, false)", value, ok)
	}
}

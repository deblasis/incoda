package fleet

import "testing"

func TestScrubEnvRemovesInheritedLaneState(t *testing.T) {
	in := []string{"PATH=/bin", "INCODA_HELD=builds=1-2", "INCODA_OWNER=parent", "INCODA_DIR=C:/old", "HOME=/home/x"}
	out := scrubEnv(in)
	for _, e := range out {
		if len(e) >= 7 && e[:7] == "INCODA_" {
			t.Fatalf("inherited lane state survived: %q", e)
		}
	}
	if len(out) != 2 || out[0] != "PATH=/bin" || out[1] != "HOME=/home/x" {
		t.Fatalf("non-incoda variables must survive: %v", out)
	}
}

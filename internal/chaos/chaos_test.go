package chaos

import (
	"testing"
	"time"
)

func TestSampleStaysWithinBounds(t *testing.T) {
	for _, bounds := range [][2]time.Duration{{0, 0}, {0, time.Second}, {time.Millisecond, time.Second}} {
		for range 1000 {
			got := sample(bounds[0], bounds[1])
			if got < bounds[0] || got > bounds[1] {
				t.Fatalf("sample(%s, %s) = %s", bounds[0], bounds[1], got)
			}
		}
	}
}

package audio

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRoundTripAndTruncatedHeader(t *testing.T) {
	s := make([]int16, Rate)
	for i := range s {
		s[i] = int16(i % 1000)
	}
	p := filepath.Join(t.TempDir(), "a.wav")
	if err := Write(p, s); err != nil {
		t.Fatal(err)
	}
	got, err := Read(p)
	if err != nil || len(got) != len(s) || got[999] != 999 {
		t.Fatalf("round trip: len %d err %v", len(got), err)
	}
	// A recording killed before the header was finished has data size 0.
	b, _ := os.ReadFile(p)
	b[40], b[41], b[42], b[43] = 0, 0, 0, 0
	os.WriteFile(p, b, 0o644)
	got, err = Read(p)
	if err != nil || len(got) != len(s) {
		t.Fatalf("truncated header: len %d err %v", len(got), err)
	}
}

func TestQuietestPoint(t *testing.T) {
	s := make([]int16, 3*Rate)
	for i := range s {
		s[i] = 8000
	}
	for i := 2 * Rate; i < 2*Rate+Rate/5; i++ {
		s[i] = 0
	}
	p := QuietestPoint(s, Rate, 3*Rate)
	if p < 2*Rate || p > 2*Rate+Rate/5 {
		t.Fatalf("cut at %d, want inside the silent gap", p)
	}
}

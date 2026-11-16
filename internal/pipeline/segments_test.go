package pipeline

import (
	"testing"

	"github.com/orshih6/meetctl/internal/audio"
	"github.com/orshih6/meetctl/internal/diarize"
)

func TestBuildSegments(t *testing.T) {
	samples := make([]int16, 60*audio.Rate)
	turns := []diarize.Turn{
		{Start: 0, End: 3, Speaker: 0},
		{Start: 3.4, End: 6, Speaker: 0},   // joined with the previous turn
		{Start: 6.5, End: 6.7, Speaker: 1}, // too short to keep as-is: widened
		{Start: 10, End: 40, Speaker: 1},   // longer than 14 s: cut
	}
	segs := BuildSegments(turns, samples, 14, 0.6)
	if segs[0].Start != 0 || segs[0].End != 6 {
		t.Fatalf("join: %+v", segs[0])
	}
	if d := segs[1].End - segs[1].Start; d < 0.6 {
		t.Fatalf("short turn not widened: %+v", segs[1])
	}
	for _, s := range segs {
		if s.End-s.Start > 14.001 {
			t.Fatalf("segment longer than limit: %+v", s)
		}
	}
	if last := segs[len(segs)-1]; last.End != 40 {
		t.Fatalf("long turn not fully covered: %+v", last)
	}
}

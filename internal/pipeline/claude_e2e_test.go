//go:build e2e

// Real Claude Code calls for the merge and notes steps (no audio, no
// Chimege): go test -tags e2e ./internal/pipeline/ -run E2E -v
package pipeline

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/orshih6/meetctl/internal/claude"
)

func sp(s string) *string { return &s }

func TestE2EMergeAndNotesWithRealClaude(t *testing.T) {
	r := &run{dir: t.TempDir(), opt: Options{NotesLang: "en"}, log: io.Discard, claude: claude.CLI{Model: "sonnet"},
		meeting: Meeting{Title: "Deploy sync", Started: time.Now(), Terms: "urlan, Argo CD"}}
	segs := []Segment{
		{ID: 0, Start: 0, End: 4, Speaker: "S0", Chimege: sp("за маргааш урлан-гийн шинэ хувилбарыг деплой хийнэ"), Whisper: sp("Tomorrow we will deploy the new version of urlan")},
		{ID: 1, Start: 4, End: 7, Speaker: "S1", Chimege: sp("ок би арго си ди-г шалгая"), Whisper: sp("Okay, I will check Argo CD")},
		{ID: 2, Start: 7, End: 8, Speaker: "S0", Chimege: sp(""), Whisper: sp("Thank you.")},
		{ID: 3, Start: 8, End: 12, Speaker: "S0", Chimege: sp("Баасан гараг гэхэд дуусгах ёстой шүү"), Whisper: sp("It must be finished by Friday")},
	}
	speakers := []SpeakerInfo{{ID: "S0", Label: "Speaker 1", Seconds: 9}, {ID: "S1", Label: "Speaker 2", Seconds: 3}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := r.merge(ctx, segs, speakers); err != nil {
		t.Fatalf("merge: %v", err)
	}
	for _, s := range segs {
		if s.Text == nil {
			t.Fatalf("segment %d has no merged text", s.ID)
		}
		t.Logf("%d: %q", s.ID, *s.Text)
	}
	if !strings.Contains(strings.ToLower(*segs[0].Text), "deploy") || !strings.Contains(*segs[1].Text, "Argo CD") {
		t.Errorf("English terms should be in Latin script: %q / %q", *segs[0].Text, *segs[1].Text)
	}
	if strings.TrimSpace(*segs[2].Text) != "" {
		t.Errorf("a lone Whisper 'Thank you.' on silence should be empty, got %q", *segs[2].Text)
	}
	n, err := r.notes(ctx, segs, speakers, 12)
	if err != nil {
		t.Fatalf("notes: %v", err)
	}
	if n.NotesEN == "" || !strings.Contains(strings.ToLower(n.NotesEN+n.Telegram), "friday") {
		t.Fatalf("notes = %+v", n)
	}
	t.Logf("title %q\n%s", n.Title, n.NotesEN)
}

package pipeline

import (
	"fmt"
	"sort"

	"github.com/orshih6/meetctl/internal/audio"
	"github.com/orshih6/meetctl/internal/diarize"
	"github.com/orshih6/meetctl/internal/voices"
)

// Segment is one clip of one speaker, the unit both recognizers and the
// merge work on. A nil text means "not done yet".
type Segment struct {
	ID      int     `json:"id"`
	Start   float64 `json:"start"`
	End     float64 `json:"end"`
	Speaker string  `json:"speaker"` // diarization cluster id
	Chimege *string `json:"chimege"`
	Whisper *string `json:"whisper"`
	Text    *string `json:"text"`
	// Errors from a recognizer that refused this clip.
	Error string `json:"error,omitempty"`
}

// SpeakerInfo is one entry of speakers.json.
type SpeakerInfo struct {
	ID      string  `json:"id"`
	Label   string  `json:"label"`           // what the transcript shows
	Name    string  `json:"name,omitempty"`  // from a saved voice
	Score   float64 `json:"score,omitempty"` // similarity to the best saved voice
	Guess   string  `json:"guess,omitempty"` // Claude's guess from context
	Seconds float64 `json:"seconds"`
}

// Display is the name used in the transcript and notes.
func (s SpeakerInfo) Display() string {
	if s.Name != "" {
		return s.Name
	}
	if s.Guess != "" {
		return fmt.Sprintf("%s (%s?)", s.Label, s.Guess)
	}
	return s.Label
}

// BuildSpeakers names each diarized speaker from saved voices; the rest
// become "Speaker 1", "Speaker 2"… in order of first appearance.
func BuildSpeakers(d diarize.Result, profiles []voices.Profile, threshold float64) []SpeakerInfo {
	embs := map[string][]float64{}
	for id, s := range d.Speakers {
		if len(s.Embedding) > 0 {
			embs[id] = s.Embedding
		}
	}
	matches := voices.Assign(embs, profiles, threshold)

	var order []string
	seen := map[string]bool{}
	for _, t := range d.Segments {
		id := fmt.Sprint(t.Speaker)
		if !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
	}
	var out []SpeakerInfo
	n := 0
	for _, id := range order {
		info := SpeakerInfo{ID: id, Seconds: d.Speakers[id].Seconds}
		m := matches[id]
		info.Name, info.Score = m.Name, m.Score
		if m.Name != "" {
			info.Label = m.Name
		} else {
			n++
			info.Label = fmt.Sprintf("Speaker %d", n)
		}
		out = append(out, info)
	}
	return out
}

// BuildSegments turns diarization turns into clips both recognizers
// accept: neighbouring turns of one speaker are joined, turns longer than
// Chimege's 15 s limit are cut at their quietest moment, and tiny turns
// are widened to the 0.6 s minimum.
func BuildSegments(turns []diarize.Turn, samples []int16, maxLen, minLen float64) []Segment {
	turns = append([]diarize.Turn(nil), turns...)
	sort.Slice(turns, func(i, j int) bool { return turns[i].Start < turns[j].Start })
	total := audio.Seconds(len(samples))

	// Join same-speaker turns separated by a short pause, while short enough.
	var joined []diarize.Turn
	for _, t := range turns {
		if t.End-t.Start < 0.2 {
			continue
		}
		if k := len(joined) - 1; k >= 0 {
			last := &joined[k]
			if last.Speaker == t.Speaker && t.Start-last.End < 0.8 && t.End-last.Start <= maxLen {
				last.End = max(last.End, t.End)
				continue
			}
		}
		joined = append(joined, t)
	}

	var out []Segment
	add := func(start, end float64, spk int) {
		if end-start < minLen {
			mid := (start + end) / 2
			start, end = max(0, mid-minLen/2-0.05), min(total, mid+minLen/2+0.05)
		}
		out = append(out, Segment{ID: len(out) + 1, Start: round3(start), End: round3(end), Speaker: fmt.Sprint(spk)})
	}
	for _, t := range joined {
		start := t.Start
		for t.End-start > maxLen {
			// Cut between 55% and 100% of the limit, where it is quietest.
			lo := audio.Index(secs(start+maxLen*0.55), len(samples))
			hi := audio.Index(secs(start+maxLen-0.1), len(samples))
			cut := audio.Seconds(audio.QuietestPoint(samples, lo, hi))
			if cut <= start+1 {
				cut = start + maxLen
			}
			add(start, cut, t.Speaker)
			start = cut
		}
		if t.End-start >= 0.3 {
			add(start, t.End, t.Speaker)
		}
	}
	return out
}

// Clip returns the samples for a segment with 150 ms of padding each side,
// so word edges are not clipped.
func Clip(samples []int16, s Segment) []int16 {
	a := audio.Index(secs(s.Start-0.15), len(samples))
	b := audio.Index(secs(s.End+0.15), len(samples))
	return samples[a:b]
}

func round3(f float64) float64 { return float64(int(f*1000+0.5)) / 1000 }

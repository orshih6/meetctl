package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/orshih6/meetctl/internal/claude"
)

const mergeSystem = `You turn machine transcripts of an in-person meeting into what people actually said.

The team speaks Mongolian, often with English words and phrases mixed in (tech terms, product names, "deploy", "deadline", "okay"), and sometimes whole sentences or turns in English.

Every clip was recognised twice:
- CHIMEGE is a Mongolian recogniser. Its Mongolian is reliable. English words come out as Cyrillic phonetic spellings ("Эй Пи Ай" = API, "деплой" = deploy, "ок" = okay) or as wrong Mongolian words that sound similar.
- WHISPER was told the speech is English. On English speech it is reliable. On Mongolian speech it usually outputs an English translation or paraphrase, sometimes nonsense; use it only as a hint for meaning and for which English words were said. Whisper also invents short phrases on silence or noise ("Thank you.", "Bye.", "you").

For each clip write the line as spoken:
- Mongolian in Cyrillic, based on CHIMEGE, with obvious recognition errors fixed using the context.
- English words and phrases the speaker said in English, in Latin script with normal English spelling (API, deploy, pull request, Friday), even inside a Mongolian sentence.
- A clip spoken fully in English: the English, based on WHISPER.
- Do not translate, summarise, or add anything. Keep fillers only when they carry meaning.
- If a clip has no real speech (noise, a cough, a hallucination like a lone "Thank you."), return an empty text.
- Spell names and terms from the glossary exactly as given.

The CONTEXT block shows the clips just before; use it for understanding only, do not return lines for it.`

var mergeSchema = json.RawMessage(`{"type":"object","properties":{"lines":{"type":"array","items":{"type":"object","properties":{"id":{"type":"integer"},"text":{"type":"string"}},"required":["id","text"],"additionalProperties":false}}},"required":["lines"],"additionalProperties":false}`)

func strOr(p *string, d string) string {
	if p == nil {
		return d
	}
	if *p == "" {
		return "(nothing)"
	}
	return *p
}

func labels(speakers []SpeakerInfo) map[string]string {
	m := map[string]string{}
	for _, s := range speakers {
		m[s.ID] = s.Display()
	}
	return m
}

func (r *run) glossary(speakers []SpeakerInfo) string {
	var names []string
	for _, s := range speakers {
		if s.Name != "" {
			names = append(names, s.Name)
		}
	}
	names = append(names, r.meeting.People...)
	var b strings.Builder
	if len(names) > 0 {
		fmt.Fprintf(&b, "People in the meeting: %s\n", strings.Join(names, ", "))
	}
	if r.meeting.Terms != "" {
		fmt.Fprintf(&b, "Glossary: %s\n", r.meeting.Terms)
	}
	return b.String()
}

// merge asks Claude to combine both recognisers' output, 40 clips per call,
// three calls at a time. Each finished batch is saved immediately.
func (r *run) merge(ctx context.Context, segs []Segment, speakers []SpeakerInfo) error {
	var todo []int
	for i, s := range segs {
		if s.Text == nil {
			todo = append(todo, i)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	const batch = 40
	var batches [][]int
	for i := 0; i < len(todo); i += batch {
		batches = append(batches, todo[i:min(i+batch, len(todo))])
	}
	r.logf("4/5 Claude is merging the two transcripts (%d calls)", len(batches))
	lab := labels(speakers)
	gloss := r.glossary(speakers)

	var mu sync.Mutex
	var firstErr error
	done := 0
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	for _, b := range batches {
		wg.Add(1)
		sem <- struct{}{}
		go func(b []int) {
			defer wg.Done()
			defer func() { <-sem }()
			var p strings.Builder
			p.WriteString(gloss)
			if first := b[0]; first > 0 {
				p.WriteString("\nCONTEXT (earlier clips, do not return):\n")
				for _, s := range segs[max(0, first-4):first] {
					fmt.Fprintf(&p, "[%s] %s: %s\n", Clock(s.Start), lab[s.Speaker], strOr(s.Chimege, strOr(s.Whisper, "")))
				}
			}
			p.WriteString("\nCLIPS:\n")
			for _, i := range b {
				s := segs[i]
				fmt.Fprintf(&p, "\n#%d [%s] %s\nCHIMEGE: %s\nWHISPER: %s\n", s.ID, Clock(s.Start), lab[s.Speaker],
					strOr(s.Chimege, "(not available)"), strOr(s.Whisper, "(not available)"))
			}
			fmt.Fprintf(&p, "\nReturn one line per clip id (%d clips).", len(b))

			out, err := r.complete(ctx, claude.Request{System: mergeSystem, Prompt: p.String(), Schema: mergeSchema})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			var res struct {
				Lines []struct {
					ID   int    `json:"id"`
					Text string `json:"text"`
				} `json:"lines"`
			}
			if err := json.Unmarshal([]byte(out), &res); err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("merge reply: %w", err)
				}
				return
			}
			byID := map[int]string{}
			for _, l := range res.Lines {
				byID[l.ID] = strings.TrimSpace(l.Text)
			}
			for _, i := range b {
				if t, ok := byID[segs[i].ID]; ok {
					segs[i].Text = &t
				}
			}
			done++
			fmt.Fprintf(r.log, "\r    %d/%d   ", done, len(batches))
			writeJSON(r.path(SegmentsFile), segs)
		}(b)
	}
	wg.Wait()
	fmt.Fprintln(r.log)
	if firstErr != nil {
		return fmt.Errorf("merging (finished batches are saved; re-run `meetctl process`): %w", firstErr)
	}
	// Clips Claude skipped get the best raw text rather than nothing.
	for i := range segs {
		if segs[i].Text == nil {
			t := strOr(segs[i].Chimege, strOr(segs[i].Whisper, ""))
			if t == "(nothing)" {
				t = ""
			}
			segs[i].Text = &t
		}
	}
	return writeJSON(r.path(SegmentsFile), segs)
}

// complete retries a Claude call once, since a long batch occasionally
// fails on a transient error.
func (r *run) complete(ctx context.Context, req claude.Request) (string, error) {
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
		out, err := r.claude.Complete(cctx, req)
		cancel()
		if err == nil {
			return out, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return "", last
}

// transcriptLines is the merged transcript as "[mm:ss] Name: text" lines,
// consecutive clips of one speaker joined.
func transcriptLines(segs []Segment, lab map[string]string) []string {
	var out []string
	var cur strings.Builder
	lastSpk := ""
	var lastEnd float64
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, s := range segs {
		t := strings.TrimSpace(strOr(s.Text, ""))
		if t == "" || t == "(nothing)" {
			continue
		}
		if s.Speaker == lastSpk && s.Start-lastEnd < 3 && cur.Len() > 0 {
			cur.WriteString(" " + t)
		} else {
			flush()
			fmt.Fprintf(&cur, "[%s] %s: %s", Clock(s.Start), lab[s.Speaker], t)
		}
		lastSpk, lastEnd = s.Speaker, s.End
	}
	flush()
	return out
}

func (r *run) title(fallback string) string {
	if r.meeting.Title != "" {
		return r.meeting.Title
	}
	return fallback
}

func (r *run) header(speakers []SpeakerInfo, duration float64) string {
	var who []string
	for _, s := range speakers {
		who = append(who, s.Display())
	}
	return fmt.Sprintf("%s · %s · %s", r.meeting.Started.Format("2006-01-02 15:04"), Minutes(duration), strings.Join(who, ", "))
}

func (r *run) writeTranscript(segs []Segment, speakers []SpeakerInfo, duration float64) error {
	lab := labels(speakers)
	var b strings.Builder
	fmt.Fprintf(&b, "# %s · transcript\n\n%s\n\n", r.title("Meeting"), r.header(speakers, duration))
	for _, l := range transcriptLines(segs, lab) {
		// "[mm:ss] Name: text" → "**[mm:ss] Name:** text"
		if i := strings.Index(l, ": "); i > 0 {
			l = "**" + l[:i+1] + "**" + l[i+1:]
		}
		b.WriteString(l + "\n\n")
	}
	return os.WriteFile(r.path(TranscriptFile), []byte(b.String()), 0o644)
}

const notesSystem = `You write meeting notes from a transcript of an in-person team meeting. The team speaks Mongolian mixed with English. The transcript comes from speech recognition, so expect some wrong words; infer the intended meaning from context and never invent facts that are not in the transcript.

Speakers matched by a saved voice are named; others are "Speaker N". From what people say (someone addressed by name, someone saying "I'm Bat", who is asked to do what), guess the names of unnamed speakers when the transcript makes it clear; otherwise leave them unnamed.

Notes are Markdown with these sections, in this order, skipping any that would be empty:
- Summary: 3–6 bullets, the gist of the meeting.
- Decisions: what was agreed.
- Action items: a checklist "- [ ] **Who**: what (by when)"; the person is who took the task, "?" if nobody did.
- Open questions: things raised but not resolved.
- Topics: a short paragraph or bullets per topic discussed, in order, with the important details (numbers, dates, names, places).

Keep technical and English terms in English inside Mongolian text. Use the speakers' names (or Speaker N). Section headings are "##".`

var notesSchema = json.RawMessage(`{"type":"object","properties":{
"title":{"type":"string","description":"short title for the meeting, in the language mostly spoken"},
"speaker_names":{"type":"array","items":{"type":"object","properties":{"speaker":{"type":"string","description":"the Speaker N label exactly"},"name":{"type":"string"}},"required":["speaker","name"],"additionalProperties":false}},
"notes_mn":{"type":"string","description":"Markdown notes in Mongolian (Cyrillic), or empty if not requested"},
"notes_en":{"type":"string","description":"Markdown notes in English, or empty if not requested"},
"telegram":{"type":"string","description":"plain-text message under 1500 characters: summary bullets and action items, no Markdown"}
},"required":["title","speaker_names","notes_mn","notes_en","telegram"],"additionalProperties":false}`)

type notesResult struct {
	Title        string `json:"title"`
	SpeakerNames []struct {
		Speaker string `json:"speaker"`
		Name    string `json:"name"`
	} `json:"speaker_names"`
	NotesMN  string `json:"notes_mn"`
	NotesEN  string `json:"notes_en"`
	Telegram string `json:"telegram"`
}

func (r *run) notes(ctx context.Context, segs []Segment, speakers []SpeakerInfo, duration float64) (*notesResult, error) {
	if exists(r.path(NotesFile)) {
		return r.loadNotesResult(), nil
	}
	lines := transcriptLines(segs, labels(speakers))
	if len(lines) == 0 {
		return nil, fmt.Errorf("no speech was recognised in this recording")
	}
	r.logf("5/5 Claude is writing the notes")
	want := map[string]string{
		"mn":   "Write notes_mn in Mongolian; leave notes_en empty. The telegram message in Mongolian.",
		"en":   "Write notes_en in English; leave notes_mn empty. The telegram message in English.",
		"both": "Write both notes_mn (Mongolian) and notes_en (English, same content). The telegram message in Mongolian.",
	}[r.opt.NotesLang]
	if want == "" {
		return nil, fmt.Errorf("notes language must be mn, en or both")
	}
	var p strings.Builder
	fmt.Fprintf(&p, "Meeting: %s, %s long.\n", r.meeting.Started.Format("Monday 2006-01-02 15:04"), Minutes(duration))
	if r.meeting.Title != "" {
		fmt.Fprintf(&p, "Title given by the organiser: %s\n", r.meeting.Title)
	}
	p.WriteString(r.glossary(speakers))
	fmt.Fprintf(&p, "%s\n\nTRANSCRIPT:\n%s\n", want, strings.Join(lines, "\n"))

	out, err := r.complete(ctx, claude.Request{System: notesSystem, Prompt: p.String(), Schema: notesSchema})
	if err != nil {
		return nil, fmt.Errorf("writing notes: %w", err)
	}
	var n notesResult
	if err := json.Unmarshal([]byte(out), &n); err != nil {
		return nil, fmt.Errorf("notes reply: %w", err)
	}
	// Apply name guesses to unnamed speakers.
	for i := range speakers {
		for _, g := range n.SpeakerNames {
			if speakers[i].Name == "" && strings.EqualFold(strings.TrimSpace(g.Speaker), speakers[i].Label) && strings.TrimSpace(g.Name) != "" {
				speakers[i].Guess = strings.TrimSpace(g.Name)
			}
		}
	}
	if err := writeJSON(r.path(SpeakersFile), speakers); err != nil {
		return nil, err
	}
	if r.meeting.Title == "" && n.Title != "" {
		r.meeting.Title = n.Title
		SaveMeeting(r.dir, r.meeting)
	}
	writeJSON(r.path("notes.json"), n)

	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n%s\n\n", r.title(n.Title), r.header(speakers, duration))
	if s := strings.TrimSpace(n.NotesMN); s != "" {
		b.WriteString(s + "\n\n")
	}
	if s := strings.TrimSpace(n.NotesEN); s != "" {
		if strings.TrimSpace(n.NotesMN) != "" {
			b.WriteString("---\n\n# English\n\n")
		}
		b.WriteString(s + "\n\n")
	}
	fmt.Fprintf(&b, "---\n\nFull transcript: [%s](%s)\n", TranscriptFile, TranscriptFile)
	if err := os.WriteFile(r.path(NotesFile), []byte(b.String()), 0o644); err != nil {
		return nil, err
	}
	return &n, nil
}

func (r *run) loadNotesResult() *notesResult {
	var n notesResult
	if readJSON(r.path("notes.json"), &n) != nil {
		return nil
	}
	return &n
}

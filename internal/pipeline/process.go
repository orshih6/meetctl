package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/orshih6/meetctl/internal/audio"
	"github.com/orshih6/meetctl/internal/chimege"
	"github.com/orshih6/meetctl/internal/claude"
	"github.com/orshih6/meetctl/internal/diarize"
	"github.com/orshih6/meetctl/internal/paths"
	"github.com/orshih6/meetctl/internal/telegram"
	"github.com/orshih6/meetctl/internal/voices"
	"github.com/orshih6/meetctl/internal/whisper"
)

// Options control one processing run.
type Options struct {
	// Redo forces a stage and everything after it: "diarize",
	// "transcribe", "merge" or "notes".
	Redo string
	// Speakers overrides the number of people talking (0: keep/detect).
	Speakers int
	// Threshold is the clustering threshold (0: default).
	Threshold float64
	// VoiceThreshold is the similarity needed to name a speaker.
	VoiceThreshold float64
	// NotesLang is "mn", "en" or "both".
	NotesLang string
	// Telegram sends the summary when the bot is configured.
	Telegram bool
	// ClaudeModel for the merge and notes calls.
	ClaudeModel string
	Log         io.Writer
}

// Stages in order; Redo of one redoes the later ones too.
var Stages = []string{"diarize", "transcribe", "merge", "notes"}

func secs(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

type run struct {
	dir     string
	opt     Options
	meeting Meeting
	log     io.Writer
	claude  claude.CLI
}

func (r *run) logf(format string, a ...any) { fmt.Fprintf(r.log, format+"\n", a...) }

func (r *run) path(name string) string { return filepath.Join(r.dir, name) }

// Process runs every unfinished stage for the meeting in dir.
func Process(ctx context.Context, dir string, opt Options) error {
	if opt.Log == nil {
		opt.Log = os.Stderr
	}
	if opt.NotesLang == "" {
		opt.NotesLang = "both"
	}
	m, err := LoadMeeting(dir)
	if err != nil {
		return err
	}
	if opt.Speakers > 0 && opt.Speakers != m.Speakers {
		m.Speakers = opt.Speakers
		if opt.Redo == "" {
			opt.Redo = "diarize"
		}
		SaveMeeting(dir, m)
	}
	r := &run{dir: dir, opt: opt, meeting: m, log: opt.Log, claude: claude.CLI{Model: opt.ClaudeModel}}
	if !exists(r.path(AudioFile)) {
		return fmt.Errorf("%s has no %s", dir, AudioFile)
	}
	if err := r.redo(opt.Redo); err != nil {
		return err
	}
	start := time.Now()
	samples, err := r.clean(ctx)
	if err != nil {
		return err
	}
	if audio.RMS(samples) < 0.0005 {
		return errors.New("the recording is silent: give your terminal app microphone access in System Settings → Privacy & Security → Microphone, and check the input with `meetctl devices`")
	}
	d, err := r.diarize(ctx)
	if err != nil {
		return err
	}
	speakers, err := r.speakers(d)
	if err != nil {
		return err
	}
	segs, err := r.segments(d, samples)
	if err != nil {
		return err
	}
	if err := r.transcribe(ctx, samples, segs, speakers); err != nil {
		return err
	}
	if err := r.merge(ctx, segs, speakers); err != nil {
		return err
	}
	if err := r.writeTranscript(segs, speakers, d.Duration); err != nil {
		return err
	}
	notes, err := r.notes(ctx, segs, speakers, d.Duration)
	if err != nil {
		return err
	}
	// The notes may have guessed names for unknown speakers.
	if err := r.writeTranscript(segs, r.loadSpeakers(speakers), d.Duration); err != nil {
		return err
	}
	r.logf("done in %s → %s", time.Since(start).Round(time.Second), r.path(NotesFile))
	if opt.Telegram && r.meeting.Sent.IsZero() && notes != nil {
		r.sendTelegram(ctx, notes, d.Duration)
	}
	return nil
}

func (r *run) redo(stage string) error {
	if stage == "" {
		return nil
	}
	idx := -1
	for i, s := range Stages {
		if s == stage {
			idx = i
		}
	}
	if idx < 0 {
		return fmt.Errorf("--redo must be one of %s", strings.Join(Stages, ", "))
	}
	if idx <= 0 {
		os.Remove(r.path(DiarizationFile))
		os.Remove(r.path(SegmentsFile))
	}
	if idx <= 2 {
		segs, err := r.loadSegments()
		if err == nil {
			for i := range segs {
				if idx <= 1 {
					segs[i].Chimege, segs[i].Whisper, segs[i].Error = nil, nil, ""
				}
				segs[i].Text = nil
			}
			writeJSON(r.path(SegmentsFile), segs)
		}
	}
	os.Remove(r.path(NotesFile))
	r.meeting.Sent = time.Time{}
	return SaveMeeting(r.dir, r.meeting)
}

// clean writes clean.wav: an 80 Hz high-pass removes table thumps and
// air-con rumble, and dynaudnorm brings far-away speakers up to the level
// of the person next to the laptop.
func (r *run) clean(ctx context.Context) ([]int16, error) {
	p := r.path(CleanFile)
	if !exists(p) {
		r.logf("1/5 evening out the audio levels")
		out, err := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-nostdin", "-loglevel", "error",
			"-i", r.path(AudioFile),
			"-af", "highpass=f=80,dynaudnorm=f=250:g=15:p=0.9:m=20",
			"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", "-y", p+".tmp.wav").CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("ffmpeg clean: %w: %s", err, out)
		}
		if err := os.Rename(p+".tmp.wav", p); err != nil {
			return nil, err
		}
	}
	return audio.Read(p)
}

func (r *run) diarize(ctx context.Context) (diarize.Result, error) {
	p := r.path(DiarizationFile)
	if exists(p) {
		return diarize.Load(p)
	}
	if err := diarize.EnsureModels(ctx, r.log); err != nil {
		return diarize.Result{}, err
	}
	r.logf("2/5 finding who spoke when")
	d, err := diarize.Run(ctx, r.path(CleanFile), p, diarize.Options{Speakers: r.meeting.Speakers, Threshold: r.opt.Threshold}, r.log)
	if err != nil {
		return d, err
	}
	r.logf("    %d speakers, %d turns", len(d.Speakers), len(d.Segments))
	return d, nil
}

func (r *run) loadSpeakers(fallback []SpeakerInfo) []SpeakerInfo {
	var s []SpeakerInfo
	if readJSON(r.path(SpeakersFile), &s) != nil {
		return fallback
	}
	return s
}

func (r *run) speakers(d diarize.Result) ([]SpeakerInfo, error) {
	profiles, err := voices.All()
	if err != nil {
		return nil, err
	}
	th := r.opt.VoiceThreshold
	if th <= 0 {
		th = voices.DefaultThreshold
	}
	s := BuildSpeakers(d, profiles, th)
	// Keep Claude's earlier guesses unless the notes are being redone.
	if exists(r.path(NotesFile)) {
		old := r.loadSpeakers(nil)
		for i := range s {
			for _, o := range old {
				if o.ID == s[i].ID && s[i].Name == "" {
					s[i].Guess = o.Guess
				}
			}
		}
	}
	for _, x := range s {
		who := x.Label
		if x.Name != "" {
			who += fmt.Sprintf(" (voice match %.2f)", x.Score)
		} else if len(profiles) > 0 {
			who += fmt.Sprintf(" (no saved voice matched; best %.2f)", x.Score)
		}
		r.logf("    %-40s %s talking", who, Minutes(x.Seconds))
	}
	return s, writeJSON(r.path(SpeakersFile), s)
}

func (r *run) loadSegments() ([]Segment, error) {
	var s []Segment
	return s, readJSON(r.path(SegmentsFile), &s)
}

func (r *run) segments(d diarize.Result, samples []int16) ([]Segment, error) {
	if s, err := r.loadSegments(); err == nil {
		return s, nil
	}
	s := BuildSegments(d.Segments, samples, chimege.MaxClip.Seconds(), chimege.MinClip.Seconds())
	return s, writeJSON(r.path(SegmentsFile), s)
}

// transcribe runs Chimege (several clips at a time over the network) and
// Whisper (one local server) side by side over every unfinished segment.
func (r *run) transcribe(ctx context.Context, samples []int16, segs []Segment, speakers []SpeakerInfo) error {
	var needC, needW []int
	for i, s := range segs {
		if s.Chimege == nil {
			needC = append(needC, i)
		}
		if s.Whisper == nil {
			needW = append(needW, i)
		}
	}
	if len(needC)+len(needW) == 0 {
		return nil
	}
	token := paths.Setting("CHIMEGE_TOKEN")
	if token == "" && len(needC) > 0 {
		r.logf("    ! no CHIMEGE_TOKEN: Mongolian will be poor. Put it in %s", filepath.Join(paths.Home(), "env"))
		needC = nil
	}
	r.logf("3/5 transcribing %d clips (Chimege for Mongolian, Whisper for English)", len(segs))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	doneC, doneW := 0, 0
	var firstErr error
	fail := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}
	report := func() {
		fmt.Fprintf(r.log, "\r    chimege %d/%d · whisper %d/%d   ", doneC, len(needC), doneW, len(needW))
		if (doneC+doneW)%25 == 0 {
			writeJSON(r.path(SegmentsFile), segs)
		}
	}
	var wg sync.WaitGroup

	if len(needC) > 0 {
		cl := chimege.Client{Token: token}
		jobs := make(chan int)
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					text, err := cl.Transcribe(ctx, audio.Encode(Clip(samples, segs[i])))
					var ce *chimege.ClipError
					if errors.As(err, &ce) {
						mu.Lock()
						segs[i].Error = ce.Error()
						mu.Unlock()
						text, err = "", nil
					}
					if err != nil {
						fail(err)
						return
					}
					mu.Lock()
					segs[i].Chimege = &text
					doneC++
					report()
					mu.Unlock()
				}
			}()
		}
		go func() {
			defer close(jobs)
			for _, i := range needC {
				select {
				case jobs <- i:
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	if len(needW) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv, err := whisper.Start(ctx, paths.WhisperModel())
			if err != nil {
				fail(err)
				return
			}
			defer srv.Close()
			prompt := whisperPrompt(r.meeting, speakers)
			for _, i := range needW {
				if ctx.Err() != nil {
					return
				}
				text, err := srv.Transcribe(ctx, audio.Encode(Clip(samples, segs[i])), prompt)
				if err != nil {
					fail(err)
					return
				}
				mu.Lock()
				segs[i].Whisper = &text
				doneW++
				report()
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	fmt.Fprintln(r.log)
	if err := writeJSON(r.path(SegmentsFile), segs); err != nil {
		return err
	}
	if firstErr != nil {
		return fmt.Errorf("transcribing (finished clips are saved; re-run `meetctl process` to continue): %w", firstErr)
	}
	return nil
}

// whisperPrompt primes Whisper with names and terms it would mishear.
func whisperPrompt(m Meeting, speakers []SpeakerInfo) string {
	var parts []string
	for _, s := range speakers {
		if s.Name != "" {
			parts = append(parts, s.Name)
		}
	}
	parts = append(parts, m.People...)
	if m.Terms != "" {
		parts = append(parts, m.Terms)
	}
	if len(parts) == 0 {
		return ""
	}
	return "Meeting with " + strings.Join(parts, ", ") + "."
}

func (r *run) sendTelegram(ctx context.Context, n *notesResult, duration float64) {
	bot, ok := telegram.FromSettings()
	if !ok {
		return
	}
	head := fmt.Sprintf("📝 %s\n%s · %s", n.Title, r.meeting.Started.Format("2006-01-02 15:04"), Minutes(duration))
	if err := bot.Send(ctx, head+"\n\n"+n.Telegram); err != nil {
		r.logf("    ! telegram: %v", err)
		return
	}
	if err := bot.SendFile(ctx, r.path(NotesFile), "Notes · full transcript: "+r.path(TranscriptFile)); err != nil {
		r.logf("    ! telegram file: %v", err)
	}
	r.meeting.Sent = time.Now()
	SaveMeeting(r.dir, r.meeting)
	r.logf("    sent to Telegram")
}

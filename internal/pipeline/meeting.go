// Package pipeline turns a meeting's recording into a transcript and notes.
//
// A meeting is a folder. Every stage writes its result there and is skipped
// when that result already exists, so `meetctl process` can be re-run after
// a failure (or with --redo) without paying for finished work twice:
//
//	meeting.json      title, times, device, attendees
//	audio.wav         the raw recording (16 kHz mono)
//	clean.wav         high-passed and level-evened copy everything reads
//	diarization.json  who spoke when, plus a voice print per speaker
//	speakers.json     speaker → name (saved voice, or Claude's guess)
//	segments.json     each turn: Chimege text, Whisper text, merged text
//	transcript.md     the readable transcript
//	notes.md          summary, decisions, action items
package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/orshih6/meetctl/internal/paths"
)

// Meeting is meeting.json.
type Meeting struct {
	Title   string    `json:"title,omitempty"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitzero"`
	Device  string    `json:"device,omitempty"`
	// People are the attendees' names, a hint for Claude.
	People []string `json:"people,omitempty"`
	// Speakers is the number of people talking when known (0: detect).
	Speakers int `json:"speakers,omitempty"`
	// Terms are names and jargon to spell right (project names, products).
	Terms string `json:"terms,omitempty"`
	// Sent is when the summary went to Telegram.
	Sent time.Time `json:"sent,omitzero"`
}

// Files in a meeting folder.
const (
	MeetingFile     = "meeting.json"
	AudioFile       = "audio.wav"
	CleanFile       = "clean.wav"
	DiarizationFile = "diarization.json"
	SpeakersFile    = "speakers.json"
	SegmentsFile    = "segments.json"
	TranscriptFile  = "transcript.md"
	NotesFile       = "notes.md"
)

var slugRe = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// NewDir creates a folder for a meeting starting now.
func NewDir(title string, now time.Time) (string, error) {
	name := now.Format("2006-01-02_1504")
	if s := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(title), "-"), "-"); s != "" {
		if r := []rune(s); len(r) > 40 {
			s = string(r[:40])
		}
		name += "_" + s
	}
	dir := filepath.Join(paths.Meetings(), name)
	for i := 2; ; i++ {
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			break
		}
		dir = filepath.Join(paths.Meetings(), fmt.Sprintf("%s-%d", name, i))
	}
	return dir, os.MkdirAll(dir, 0o755)
}

// LoadMeeting reads meeting.json (a missing file gives a zero Meeting).
func LoadMeeting(dir string) (Meeting, error) {
	var m Meeting
	err := readJSON(filepath.Join(dir, MeetingFile), &m)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	return m, err
}

// SaveMeeting writes meeting.json.
func SaveMeeting(dir string, m Meeting) error {
	return writeJSON(filepath.Join(dir, MeetingFile), m)
}

// List returns meeting folders, newest first.
func List() ([]string, error) {
	entries, err := os.ReadDir(paths.Meetings())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		p := filepath.Join(paths.Meetings(), e.Name())
		if _, err := os.Stat(filepath.Join(p, AudioFile)); e.IsDir() && err == nil {
			dirs = append(dirs, p)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
	return dirs, nil
}

// Find resolves "", "latest", a folder path, or a folder name prefix.
func Find(arg string) (string, error) {
	if arg != "" && arg != "latest" {
		if st, err := os.Stat(paths.Expand(arg)); err == nil && st.IsDir() {
			return filepath.Abs(paths.Expand(arg))
		}
	}
	dirs, err := List()
	if err != nil {
		return "", err
	}
	if len(dirs) == 0 {
		return "", fmt.Errorf("no meetings in %s yet", paths.Meetings())
	}
	if arg == "" || arg == "latest" {
		return dirs[0], nil
	}
	for _, d := range dirs {
		if strings.HasPrefix(filepath.Base(d), arg) || strings.Contains(filepath.Base(d), arg) {
			return d, nil
		}
	}
	return "", fmt.Errorf("no meeting matching %q in %s", arg, paths.Meetings())
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Clock formats seconds as m:ss or h:mm:ss.
func Clock(sec float64) string {
	s := int(sec)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s%3600/60, s%60)
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}

// Minutes formats a length as "40 s", "52 min" or "1 h 05 min".
func Minutes(sec float64) string {
	if sec < 60 {
		return fmt.Sprintf("%d s", int(sec+0.5))
	}
	m := int(sec/60 + 0.5)
	if m >= 60 {
		return fmt.Sprintf("%d h %02d min", m/60, m%60)
	}
	return fmt.Sprintf("%d min", max(m, 1))
}

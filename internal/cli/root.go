// Package cli is meetctl's command line.
package cli

import (
	"context"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/orshih6/meetctl/internal/paths"
	"github.com/orshih6/meetctl/internal/pipeline"
)

// Execute runs the command line.
func Execute() error {
	root := &cobra.Command{
		Use:   "meetctl",
		Short: "Record in-person meetings on the Mac mic; get a transcript with names and notes",
		Long: `meetctl records a meeting with the Mac's microphone, then finds who spoke
when, transcribes every turn with Chimege (Mongolian) and Whisper (English),
lets Claude merge the two into what was really said, and writes notes:
summary, decisions, action items. Speakers with a saved voice
(meetctl enroll) are named automatically.

  meetctl start --title "Weekly sync"   start recording in the background
  meetctl status                        is it recording, and hearing anything?
  meetctl stop                          stop, then transcribe and write notes

Meetings are saved in ` + paths.Meetings() + `.`,
		SilenceUsage: true,
	}
	root.AddCommand(setupCmd(), devicesCmd(), startCmd(), stopCmd(), statusCmd(), recordCmd(),
		processCmd(), enrollCmd(), voicesCmd(), listCmd(), showCmd())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return root.ExecuteContext(ctx)
}

// recordFlags are shared by start and record.
type recordFlags struct {
	title, device, people, terms string
	speakers                     int
}

func (f *recordFlags) add(c *cobra.Command) {
	c.Flags().StringVarP(&f.title, "title", "t", "", "meeting title (Claude names it otherwise)")
	c.Flags().StringVarP(&f.device, "device", "d", "", "microphone name or part of it (default: the MacBook mic; see `meetctl devices`)")
	c.Flags().StringVarP(&f.people, "people", "p", "", "attendees, comma separated, helps naming and spelling")
	c.Flags().StringVar(&f.terms, "terms", "", "names and jargon to spell right, comma separated")
	c.Flags().IntVarP(&f.speakers, "speakers", "n", 0, "how many people will talk, if you know (better speaker split)")
}

func (f *recordFlags) meeting() pipeline.Meeting {
	return pipeline.Meeting{Title: f.title, People: splitList(f.people), Terms: f.terms, Speakers: f.speakers}
}

// processFlags are shared by stop, record and process.
type processFlags struct {
	notesLang  string
	noTelegram bool
	threshold  float64
	voiceTh    float64
	model      string
}

func (f *processFlags) add(c *cobra.Command) {
	c.Flags().StringVar(&f.notesLang, "notes", envOr("MEETCTL_NOTES_LANG", "both"), "notes language: mn, en or both")
	c.Flags().BoolVar(&f.noTelegram, "no-telegram", false, "do not send the summary to Telegram")
	c.Flags().Float64Var(&f.threshold, "cluster-threshold", envFloat("MEETCTL_CLUSTER_THRESHOLD"), "speaker clustering threshold; lower finds more speakers (default 0.5)")
	c.Flags().Float64Var(&f.voiceTh, "voice-threshold", envFloat("MEETCTL_VOICE_THRESHOLD"), "similarity needed to name a speaker from a saved voice (default 0.55)")
	c.Flags().StringVar(&f.model, "model", envOr("MEETCTL_CLAUDE_MODEL", ""), "Claude model for merging and notes (default opus)")
}

func (f *processFlags) options(redo string, speakers int) pipeline.Options {
	return pipeline.Options{
		Redo: redo, Speakers: speakers, Threshold: f.threshold, VoiceThreshold: f.voiceTh,
		NotesLang: f.notesLang, Telegram: !f.noTelegram, ClaudeModel: f.model, Log: os.Stderr,
	}
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func envOr(key, def string) string {
	if v := paths.Setting(key); v != "" {
		return v
	}
	return def
}

func envFloat(key string) float64 {
	f, _ := strconv.ParseFloat(paths.Setting(key), 64)
	return f
}

package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/orshih6/meetctl/internal/audio"
	"github.com/orshih6/meetctl/internal/claude"
	"github.com/orshih6/meetctl/internal/diarize"
	"github.com/orshih6/meetctl/internal/paths"
	"github.com/orshih6/meetctl/internal/pipeline"
	"github.com/orshih6/meetctl/internal/recorder"
	"github.com/orshih6/meetctl/internal/telegram"
	"github.com/orshih6/meetctl/internal/voices"
	"github.com/orshih6/meetctl/internal/whisper"
)

const whisperURL = "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-large-v3-turbo-q8_0.bin"

func setupCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "setup",
		Short: "Check tools, download models, and confirm keys (run once)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			ok := true
			check := func(name string, err error) {
				if err != nil {
					ok = false
					fmt.Printf("✗ %-14s %v\n", name, err)
				} else {
					fmt.Printf("✓ %s\n", name)
				}
			}
			_, err := exec.LookPath("ffmpeg")
			if err != nil {
				err = fmt.Errorf("brew install ffmpeg")
			}
			check("ffmpeg", err)
			check("whisper.cpp", whisper.CheckAvailable())
			check("uv", diarize.CheckUV())
			check("claude", claude.CLI{}.CheckAvailable())

			if m := paths.WhisperModel(); fileExists(m) {
				check("whisper model", nil)
			} else {
				fmt.Println("  downloading Whisper large-v3-turbo (874 MB)…")
				os.MkdirAll(filepath.Dir(m), 0o755)
				check("whisper model", diarize.Download(ctx, whisperURL, m))
			}
			check("speaker models", diarize.EnsureModels(ctx, os.Stdout))
			fmt.Println("  preparing the diarizer's Python environment (first time takes a minute)…")
			check("diarizer", diarize.Warm(ctx))

			if paths.Setting("CHIMEGE_TOKEN") != "" {
				check("chimege token", nil)
			} else {
				check("chimege token", fmt.Errorf("add CHIMEGE_TOKEN=… (console.chimege.com) to %s", filepath.Join(paths.Home(), "env")))
			}
			if _, has := telegram.FromSettings(); has {
				check("telegram", nil)
			} else {
				fmt.Println("- telegram       not configured (TELEGRAM_BOT_TOKEN / TELEGRAM_CHAT_ID); summaries stay local")
			}
			dev, err := recorder.Resolve(ctx, paths.Setting("MEETCTL_DEVICE"))
			if err == nil {
				fmt.Printf("✓ microphone     %s\n", dev)
			} else {
				check("microphone", err)
			}
			fmt.Printf("\nmeetings go to %s\n", paths.Meetings())
			if !ok {
				return fmt.Errorf("fix the ✗ items and run `meetctl setup` again")
			}
			fmt.Println("ready. Next: `meetctl enroll <name>` for each teammate, then `meetctl start`.")
			return nil
		},
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func enrollCmd() *cobra.Command {
	var seconds int
	var from, device string
	c := &cobra.Command{
		Use:   "enroll <name>",
		Short: "Save a person's voice so meetings name them automatically",
		Long: `Records the person talking for --seconds (default 25) and saves a voice print.
Have them talk normally, in the language they use in meetings, at the
distance they usually sit from the laptop. --from uses an existing
recording of only that person instead.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name := strings.TrimSpace(args[0])
			if err := diarize.EnsureModels(ctx, os.Stderr); err != nil {
				return err
			}
			tmp, err := os.MkdirTemp("", "meetctl-enroll-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmp)
			wav := filepath.Join(tmp, "voice.wav")
			if from != "" {
				out, err := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-i", paths.Expand(from),
					"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", "-y", wav).CombinedOutput()
				if err != nil {
					return fmt.Errorf("converting %s: %w: %s", from, err, out)
				}
			} else {
				dev, err := recorder.Resolve(ctx, firstNonEmpty(device, paths.Setting("MEETCTL_DEVICE")))
				if err != nil {
					return err
				}
				fmt.Printf("%s, talk for %d seconds about anything (your work, your day).\nPress Enter to start…", name, seconds)
				bufio.NewReader(os.Stdin).ReadString('\n')
				fmt.Println("● recording…")
				args := append([]string{"-t", fmt.Sprint(seconds)}, recorder.Args(dev, wav, false)...)
				rctx, cancel := context.WithTimeout(ctx, time.Duration(seconds+10)*time.Second)
				defer cancel()
				if out, err := exec.CommandContext(rctx, "ffmpeg", args...).CombinedOutput(); err != nil {
					return fmt.Errorf("recording: %w: %s", err, out)
				}
				fmt.Println("■ done")
			}
			s, err := audio.Read(wav)
			if err != nil {
				return err
			}
			if audio.RMS(s) < 0.001 {
				return fmt.Errorf("the recording is (nearly) silent; check microphone access and `meetctl devices`")
			}
			emb, err := diarize.Embed(ctx, wav)
			if err != nil {
				return err
			}
			// Warn when this voice is very close to someone already saved.
			others, _ := voices.All()
			for _, o := range others {
				if !strings.EqualFold(o.Name, name) {
					if sim := voices.Cosine(emb, o.Embedding); sim > 0.6 {
						fmt.Printf("  ! sounds very like %s (%.2f); naming may mix them up\n", o.Name, sim)
					}
				}
			}
			if err := voices.Save(voices.Profile{Name: name, Embedding: emb, Created: time.Now()}); err != nil {
				return err
			}
			fmt.Printf("✓ saved %s's voice\n", name)
			return nil
		},
	}
	c.Flags().IntVar(&seconds, "seconds", 25, "how long to record")
	c.Flags().StringVar(&from, "from", "", "use this audio file instead of recording")
	c.Flags().StringVarP(&device, "device", "d", "", "microphone (default as in `meetctl devices`)")
	return c
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func voicesCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "voices",
		Short: "List saved voices (`meetctl voices rm <name>` deletes one)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			all, err := voices.All()
			if err != nil {
				return err
			}
			if len(all) == 0 {
				fmt.Println("no saved voices; add one with `meetctl enroll <name>`")
			}
			for _, p := range all {
				fmt.Printf("%-20s saved %s\n", p.Name, p.Created.Format("2006-01-02"))
			}
			return nil
		},
	}
	c.AddCommand(&cobra.Command{
		Use:   "rm <name>",
		Short: "Delete a saved voice",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := voices.Remove(args[0]); err != nil {
				return err
			}
			fmt.Println("deleted", args[0])
			return nil
		},
	})
	return c
}

func listCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List recorded meetings",
		RunE: func(cmd *cobra.Command, _ []string) error {
			dirs, err := pipeline.List()
			if err != nil {
				return err
			}
			if len(dirs) == 0 {
				fmt.Println("no meetings yet")
			}
			for _, d := range dirs {
				m, _ := pipeline.LoadMeeting(d)
				status := "not processed"
				if fileExists(filepath.Join(d, pipeline.NotesFile)) {
					status = "notes ready"
				} else if fileExists(filepath.Join(d, pipeline.SegmentsFile)) {
					status = "partly processed"
				}
				length := ""
				if !m.Ended.IsZero() {
					length = pipeline.Minutes(m.Ended.Sub(m.Started).Seconds())
				}
				fmt.Printf("%-34s %-9s %-17s %s\n", filepath.Base(d), length, status, m.Title)
			}
			return nil
		},
	}
}

func showCmd() *cobra.Command {
	var transcript bool
	c := &cobra.Command{
		Use:   "show [meeting]",
		Short: "Print a meeting's notes (or --transcript)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			arg := ""
			if len(args) > 0 {
				arg = args[0]
			}
			dir, err := pipeline.Find(arg)
			if err != nil {
				return err
			}
			name := pipeline.NotesFile
			if transcript {
				name = pipeline.TranscriptFile
			}
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return fmt.Errorf("%s not written yet; run `meetctl process %s`", name, filepath.Base(dir))
			}
			fmt.Print(string(b))
			return nil
		},
	}
	c.Flags().BoolVar(&transcript, "transcript", false, "print the full transcript")
	return c
}

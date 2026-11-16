package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/orshih6/meetctl/internal/audio"
	"github.com/orshih6/meetctl/internal/paths"
	"github.com/orshih6/meetctl/internal/pipeline"
	"github.com/orshih6/meetctl/internal/recorder"
)

// state is ~/.meetctl/current.json, the recording `start` left running.
type state struct {
	PID     int       `json:"pid"`
	Dir     string    `json:"dir"`
	Device  string    `json:"device"`
	Started time.Time `json:"started"`
}

func loadState() (state, bool) {
	var s state
	b, err := os.ReadFile(paths.State())
	if err != nil || json.Unmarshal(b, &s) != nil {
		return s, false
	}
	return s, true
}

func devicesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "devices",
		Short: "List microphones and show which one meetctl uses",
		RunE: func(cmd *cobra.Command, _ []string) error {
			devs, err := recorder.Devices(cmd.Context())
			if err != nil {
				return err
			}
			chosen, _ := recorder.Resolve(cmd.Context(), paths.Setting("MEETCTL_DEVICE"))
			for _, d := range devs {
				mark := "  "
				if d == chosen {
					mark = "→ "
				}
				fmt.Println(mark + d)
			}
			fmt.Println("\n→ is used by default. Pick another with --device \"<part of name>\" or MEETCTL_DEVICE in ~/.meetctl/env.")
			return nil
		},
	}
}

// prepare resolves the mic and creates the meeting folder.
func prepare(ctx context.Context, f *recordFlags) (string, string, error) {
	want := f.device
	if want == "" {
		want = paths.Setting("MEETCTL_DEVICE")
	}
	device, err := recorder.Resolve(ctx, want)
	if err != nil {
		return "", "", err
	}
	now := time.Now()
	dir, err := pipeline.NewDir(f.title, now)
	if err != nil {
		return "", "", err
	}
	m := f.meeting()
	m.Started, m.Device = now, device
	return dir, device, pipeline.SaveMeeting(dir, m)
}

func startCmd() *cobra.Command {
	var f recordFlags
	c := &cobra.Command{
		Use:   "start",
		Short: "Start recording in the background (stop with `meetctl stop`)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if s, ok := loadState(); ok && recorder.Alive(s.PID) {
				return fmt.Errorf("already recording since %s into %s; run `meetctl stop` first", s.Started.Format("15:04"), s.Dir)
			}
			dir, device, err := prepare(cmd.Context(), &f)
			if err != nil {
				return err
			}
			wav := filepath.Join(dir, pipeline.AudioFile)
			pid, err := recorder.StartDetached(device, wav, filepath.Join(dir, "record.log"))
			if err != nil {
				return err
			}
			s := state{PID: pid, Dir: dir, Device: device, Started: time.Now()}
			b, _ := json.MarshalIndent(s, "", "  ")
			os.MkdirAll(paths.Home(), 0o755)
			if err := os.WriteFile(paths.State(), b, 0o644); err != nil {
				return err
			}
			fmt.Printf("● recording from %q\n  %s\n", device, dir)
			// Check after a few seconds that the mic delivers sound.
			time.Sleep(3 * time.Second)
			if !recorder.Alive(pid) {
				log, _ := os.ReadFile(filepath.Join(dir, "record.log"))
				os.Remove(paths.State())
				return fmt.Errorf("ffmpeg stopped right away: %s", string(log))
			}
			reportLevel(wav)
			fmt.Println("  stop with: meetctl stop")
			return nil
		},
	}
	f.add(c)
	return c
}

// reportLevel prints how loud the last two seconds were, and warns about
// silence (which is what macOS gives when microphone access is denied).
func reportLevel(wav string) {
	s, err := audio.Read(wav)
	if err != nil || len(s) == 0 {
		fmt.Println("  ! no audio written yet")
		return
	}
	last := s[max(0, len(s)-2*audio.Rate):]
	rms := audio.RMS(last)
	switch {
	case rms < 0.0003:
		fmt.Println("  ! the mic gives pure silence. Allow microphone access for your terminal app:\n    System Settings → Privacy & Security → Microphone, then `meetctl stop` and start again.")
	case rms < 0.003:
		fmt.Printf("  mic level: quiet (%.4f); fine if nobody is talking right now\n", rms)
	default:
		fmt.Printf("  mic level: ok (%.3f)\n", rms)
	}
}

func statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show whether a recording is running and if the mic hears anything",
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, ok := loadState()
			if !ok || !recorder.Alive(s.PID) {
				fmt.Println("not recording")
				if ok {
					fmt.Printf("last recording: %s (run `meetctl stop` to process it)\n", s.Dir)
				}
				return nil
			}
			wav := filepath.Join(s.Dir, pipeline.AudioFile)
			st, _ := os.Stat(wav)
			var size int64
			if st != nil {
				size = st.Size()
			}
			fmt.Printf("● recording for %s from %q\n  %s (%.1f MB)\n",
				time.Since(s.Started).Round(time.Second), s.Device, s.Dir, float64(size)/1e6)
			reportLevel(wav)
			return nil
		},
	}
}

func stopCmd() *cobra.Command {
	var pf processFlags
	var noProcess, detach bool
	c := &cobra.Command{
		Use:   "stop",
		Short: "Stop the recording, then transcribe it and write notes",
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, ok := loadState()
			if !ok {
				return errors.New("nothing is recording (no ~/.meetctl/current.json)")
			}
			if err := recorder.Stop(s.PID, 15*time.Second); err != nil {
				fmt.Fprintln(os.Stderr, "  !", err)
			}
			os.Remove(paths.State())
			m, _ := pipeline.LoadMeeting(s.Dir)
			m.Ended = time.Now()
			pipeline.SaveMeeting(s.Dir, m)
			fmt.Printf("■ stopped after %s\n  %s\n", m.Ended.Sub(s.Started).Round(time.Second), s.Dir)
			if noProcess {
				fmt.Printf("process later with: meetctl process %q\n", s.Dir)
				return nil
			}
			if detach {
				return processDetached(s.Dir, &pf)
			}
			return pipeline.Process(cmd.Context(), s.Dir, pf.options("", 0))
		},
	}
	pf.add(c)
	c.Flags().BoolVar(&noProcess, "no-process", false, "only stop; process later with `meetctl process`")
	c.Flags().BoolVarP(&detach, "background", "b", false, "process in the background; the notes arrive on Telegram")
	return c
}

// processDetached runs `meetctl process` in its own session, logging to
// process.log in the meeting folder.
func processDetached(dir string, pf *processFlags) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	logPath := filepath.Join(dir, "process.log")
	logf, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer logf.Close()
	args := []string{"process", dir, "--notes", pf.notesLang}
	if pf.noTelegram {
		args = append(args, "--no-telegram")
	}
	if pf.model != "" {
		args = append(args, "--model", pf.model)
	}
	if pf.threshold > 0 {
		args = append(args, "--cluster-threshold", fmt.Sprint(pf.threshold))
	}
	if pf.voiceTh > 0 {
		args = append(args, "--voice-threshold", fmt.Sprint(pf.voiceTh))
	}
	c := exec.Command(self, args...)
	c.Stdout, c.Stderr = logf, logf
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	recorder.KeepAwake(c.Process.Pid)
	c.Process.Release()
	fmt.Printf("processing in the background; follow it with:\n  tail -f %q\n", logPath)
	return nil
}

func recordCmd() *cobra.Command {
	var f recordFlags
	var pf processFlags
	var noProcess bool
	c := &cobra.Command{
		Use:   "record",
		Short: "Record in this terminal until Ctrl+C, then transcribe and write notes",
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, device, err := prepare(cmd.Context(), &f)
			if err != nil {
				return err
			}
			wav := filepath.Join(dir, pipeline.AudioFile)
			fmt.Printf("● recording from %q into %s\n  press Ctrl+C to stop\n", device, dir)
			// Ctrl+C goes to ffmpeg too, which then finishes the WAV; this
			// process waits for it instead of dying.
			sig := make(chan os.Signal, 1)
			signal.Notify(sig, os.Interrupt)
			defer signal.Stop(sig)
			rec := exec.Command("ffmpeg", recorder.Args(device, wav, true)...)
			rec.Stdout, rec.Stderr = os.Stdout, os.Stderr
			if err := rec.Start(); err != nil {
				return err
			}
			recorder.KeepAwake(rec.Process.Pid)
			started := time.Now()
			rec.Wait()
			m, _ := pipeline.LoadMeeting(dir)
			m.Ended = time.Now()
			pipeline.SaveMeeting(dir, m)
			fmt.Printf("\n■ stopped after %s\n", time.Since(started).Round(time.Second))
			if noProcess {
				return nil
			}
			signal.Stop(sig)
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			return pipeline.Process(ctx, dir, pf.options("", 0))
		},
	}
	f.add(c)
	pf.add(c)
	c.Flags().BoolVar(&noProcess, "no-process", false, "only record")
	return c
}

func processCmd() *cobra.Command {
	var pf processFlags
	var redo string
	var speakers int
	c := &cobra.Command{
		Use:   "process [meeting]",
		Short: "Transcribe a recorded meeting and write notes (resumes where it stopped)",
		Long: `Process the latest meeting, or the one named (folder path or part of its name).
Finished stages are kept; --redo starts again from a stage:
  diarize     who spoke when (use with --speakers N if it found too many/few)
  transcribe  Chimege + Whisper
  merge       Claude's merged transcript
  notes       the notes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			arg := ""
			if len(args) > 0 {
				arg = args[0]
			}
			dir, err := pipeline.Find(arg)
			if err != nil {
				return err
			}
			if s, ok := loadState(); ok && s.Dir == dir && recorder.Alive(s.PID) {
				return errors.New("this meeting is still recording; run `meetctl stop`")
			}
			fmt.Fprintln(os.Stderr, dir)
			return pipeline.Process(cmd.Context(), dir, pf.options(redo, speakers))
		},
	}
	pf.add(c)
	c.Flags().StringVar(&redo, "redo", "", "redo from stage: diarize, transcribe, merge, notes")
	c.Flags().IntVarP(&speakers, "speakers", "n", 0, "exact number of people who talked (redoes the speaker split)")
	return c
}

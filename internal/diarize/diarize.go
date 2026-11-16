// Package diarize finds who spoke when, and computes voice prints, by
// running the embedded diarize.py (sherpa-onnx) with uv.
//
// sherpa-onnx runs the pyannote segmentation-3.0 model and a WeSpeaker
// ResNet34 speaker embedding as ONNX on the CPU. Unlike pyannote's own
// pipeline it needs no HuggingFace account, and it fits an 8 GB Mac.
package diarize

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/orshih6/meetctl/internal/paths"
)

//go:embed diarize.py
var script []byte

const (
	segDir  = "sherpa-onnx-pyannote-segmentation-3-0"
	segURL  = "https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-segmentation-models/sherpa-onnx-pyannote-segmentation-3-0.tar.bz2"
	embFile = "wespeaker_en_voxceleb_resnet34_LM.onnx"
	embURL  = "https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/wespeaker_en_voxceleb_resnet34_LM.onnx"
)

// Turn is one stretch of speech by one speaker, in seconds.
type Turn struct {
	Start   float64 `json:"start"`
	End     float64 `json:"end"`
	Speaker int     `json:"speaker"`
}

// Speaker is a cluster's total speaking time and its voice print.
type Speaker struct {
	Seconds   float64   `json:"seconds"`
	Embedding []float64 `json:"embedding"`
}

// Result is diarize.py's output.
type Result struct {
	Duration float64            `json:"duration"`
	Segments []Turn             `json:"segments"`
	Speakers map[string]Speaker `json:"speakers"`
}

// Options tune clustering.
type Options struct {
	// Speakers, when positive, is the exact number of people talking.
	Speakers int
	// Threshold is the clustering threshold; lower splits into more
	// speakers. 0 means the default.
	Threshold float64
}

// DefaultThreshold suits a laptop microphone in a meeting room.
const DefaultThreshold = 0.5

func scriptPath() (string, error) {
	p := filepath.Join(paths.Home(), "diarize.py")
	if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, script) {
		return p, nil
	}
	if err := os.MkdirAll(paths.Home(), 0o755); err != nil {
		return "", err
	}
	return p, os.WriteFile(p, script, 0o644)
}

// CheckUV explains how to install uv when it is missing.
func CheckUV() error {
	if _, err := exec.LookPath("uv"); err != nil {
		return fmt.Errorf("uv not found; install it with `brew install uv`")
	}
	return nil
}

func run(ctx context.Context, progress io.Writer, args ...string) error {
	if err := CheckUV(); err != nil {
		return err
	}
	sp, err := scriptPath()
	if err != nil {
		return err
	}
	threads := max(2, runtime.NumCPU()-2)
	full := append([]string{"run", "--quiet", "--script", sp}, args...)
	full = append(full, "--models", paths.Models(), "--threads", fmt.Sprint(threads))
	cmd := exec.CommandContext(ctx, "uv", full...)
	var stderr bytes.Buffer
	pr, pw := io.Pipe()
	cmd.Stderr = pw
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := sc.Text()
			stderr.WriteString(line + "\n")
			if progress != nil && (strings.HasPrefix(line, "diarizing:") || strings.HasPrefix(line, "computing")) {
				fmt.Fprintf(progress, "\r  %s   ", line)
			}
		}
	}()
	err = cmd.Run()
	pw.Close()
	<-done
	if progress != nil {
		fmt.Fprintln(progress)
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 800 {
			msg = "…" + msg[len(msg)-800:]
		}
		return fmt.Errorf("diarize.py: %w: %s", err, msg)
	}
	return nil
}

// Run diarizes wav (16 kHz mono) and writes the result to out.
func Run(ctx context.Context, wav, out string, opt Options, progress io.Writer) (Result, error) {
	th := opt.Threshold
	if th <= 0 {
		th = DefaultThreshold
	}
	if err := run(ctx, progress, "diarize", "--wav", wav, "--out", out,
		"--speakers", fmt.Sprint(opt.Speakers), "--threshold", fmt.Sprint(th)); err != nil {
		return Result{}, err
	}
	return Load(out)
}

// Load reads a saved Result.
func Load(path string) (Result, error) {
	var r Result
	b, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(b, &r)
}

// Embed computes one voice print for a recording of a single person.
func Embed(ctx context.Context, wav string) ([]float64, error) {
	out, err := os.CreateTemp("", "meetctl-embed-*.json")
	if err != nil {
		return nil, err
	}
	out.Close()
	defer os.Remove(out.Name())
	if err := run(ctx, nil, "embed", "--wav", wav, "--out", out.Name()); err != nil {
		return nil, err
	}
	var r struct {
		Embedding []float64 `json:"embedding"`
	}
	b, err := os.ReadFile(out.Name())
	if err != nil {
		return nil, err
	}
	return r.Embedding, json.Unmarshal(b, &r)
}

// ModelsReady reports whether both models are downloaded.
func ModelsReady() bool {
	_, e1 := os.Stat(filepath.Join(paths.Models(), segDir, "model.onnx"))
	_, e2 := os.Stat(filepath.Join(paths.Models(), embFile))
	return e1 == nil && e2 == nil
}

// EnsureModels downloads whichever model is missing.
func EnsureModels(ctx context.Context, log io.Writer) error {
	dir := paths.Models()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, segDir, "model.onnx")); err != nil {
		fmt.Fprintln(log, "  downloading speaker segmentation model (pyannote 3.0, 6 MB)…")
		tarPath := filepath.Join(dir, "seg.tar.bz2")
		if err := Download(ctx, segURL, tarPath); err != nil {
			return err
		}
		defer os.Remove(tarPath)
		if out, err := exec.CommandContext(ctx, "tar", "xjf", tarPath, "-C", dir).CombinedOutput(); err != nil {
			return fmt.Errorf("extracting segmentation model: %w: %s", err, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, embFile)); err != nil {
		fmt.Fprintln(log, "  downloading speaker embedding model (WeSpeaker ResNet34, 27 MB)…")
		if err := Download(ctx, embURL, filepath.Join(dir, embFile)); err != nil {
			return err
		}
	}
	return nil
}

// Warm makes uv build the script's environment now (sherpa-onnx, numpy),
// so the first meeting does not wait for it.
func Warm(ctx context.Context) error {
	if err := CheckUV(); err != nil {
		return err
	}
	sp, err := scriptPath()
	if err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "uv", "run", "--quiet", "--script", sp, "--help").CombinedOutput()
	if err != nil {
		return fmt.Errorf("preparing diarizer environment: %w: %s", err, out)
	}
	return nil
}

// Download fetches url to path atomically.
func Download(ctx context.Context, url, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", url, resp.Status)
	}
	tmp := path + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

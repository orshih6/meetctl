// Package whisper runs whisper.cpp's whisper-server locally so every
// speaker turn can be transcribed separately without reloading the model.
//
// meetctl asks Whisper for English. On English speech that is accurate; on
// Mongolian speech Whisper usually answers with an English rendering, which
// still tells Claude what was meant and which English terms were used.
package whisper

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Server is a running whisper-server.
type Server struct {
	cmd  *exec.Cmd
	base string
	log  bytes.Buffer
}

// CheckAvailable explains how to install whisper.cpp when it is missing.
func CheckAvailable() error {
	if _, err := exec.LookPath("whisper-server"); err != nil {
		return fmt.Errorf("whisper-server not found; install it with `brew install whisper-cpp`")
	}
	return nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// Start launches whisper-server with model and waits until it answers.
func Start(ctx context.Context, model string) (*Server, error) {
	if err := CheckAvailable(); err != nil {
		return nil, err
	}
	if _, err := os.Stat(model); err != nil {
		return nil, fmt.Errorf("Whisper model %s missing; run `meetctl setup`", model)
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	s := &Server{base: fmt.Sprintf("http://127.0.0.1:%d", port)}
	s.cmd = exec.CommandContext(ctx, "whisper-server",
		"--model", model,
		"--host", "127.0.0.1", "--port", fmt.Sprint(port),
		"--language", "en",
		"--threads", fmt.Sprint(max(2, runtime.NumCPU()-2)),
		"--no-timestamps",
	)
	s.cmd.Stdout = &s.log
	s.cmd.Stderr = &s.log
	if err := s.cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting whisper-server: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- s.cmd.Wait() }()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		select {
		case err := <-exited:
			return nil, fmt.Errorf("whisper-server exited: %v: %s", err, tail(s.log.String()))
		case <-time.After(300 * time.Millisecond):
		}
		resp, err := http.Get(s.base + "/")
		if err == nil {
			resp.Body.Close()
			return s, nil
		}
	}
	s.Close()
	return nil, fmt.Errorf("whisper-server did not start within 2 minutes: %s", tail(s.log.String()))
}

// Transcribe sends one WAV clip and returns Whisper's text.
func (s *Server) Transcribe(ctx context.Context, wav []byte, prompt string) (string, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "clip.wav")
	fw.Write(wav)
	mw.WriteField("response_format", "json")
	mw.WriteField("language", "en")
	mw.WriteField("temperature", "0.0")
	if prompt != "" {
		mw.WriteField("prompt", prompt)
	}
	mw.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+"/inference", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("whisper-server %s: %s", resp.Status, tail(string(b)))
	}
	var r struct {
		Text  string `json:"text"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return "", fmt.Errorf("whisper-server reply: %w", err)
	}
	if r.Error != "" {
		return "", fmt.Errorf("whisper-server: %s", r.Error)
	}
	return strings.Join(strings.Fields(r.Text), " "), nil
}

// Close stops the server.
func (s *Server) Close() {
	if s.cmd != nil && s.cmd.Process != nil {
		s.cmd.Process.Kill()
	}
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		return "…" + s[len(s)-400:]
	}
	return s
}

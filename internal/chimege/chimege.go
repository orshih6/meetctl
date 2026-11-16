// Package chimege transcribes Mongolian speech with Chimege
// (api.chimege.com). In our tests on real Mongolian speech it was far
// ahead of ElevenLabs Scribe, OpenAI's transcription models and Whisper
// (including Mongolian fine-tunes).
//
// One request carries one clip of at most 15 s and at least 0.5 s.
package chimege

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const endpoint = "https://api.chimege.com/v1.2/transcribe"

// MaxClip and MinClip are Chimege's limits, with a margin.
const (
	MaxClip = 14 * time.Second
	MinClip = 600 * time.Millisecond
)

// Client calls Chimege with a token from console.chimege.com.
type Client struct {
	Token string
	HTTP  *http.Client
}

// Transcribe returns Chimege's text for one WAV clip ("" for no speech).
// Rate limits and server errors are retried with backoff.
func (c Client) Transcribe(ctx context.Context, wav []byte) (string, error) {
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	var last error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Duration(attempt*attempt) * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(wav))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Punctuate", "true")
		req.Header.Set("Token", c.Token)
		resp, err := hc.Do(req)
		if err != nil {
			last = err
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		text := strings.TrimSpace(string(body))
		switch {
		case resp.StatusCode == http.StatusOK:
			return text, nil
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			last = fmt.Errorf("chimege %d: %s", resp.StatusCode, clip(text))
			continue
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			return "", fmt.Errorf("chimege rejected the token (%d): %s", resp.StatusCode, clip(text))
		default:
			// A clip Chimege cannot use (too short, no speech) is not fatal.
			return "", &ClipError{Status: resp.StatusCode, Body: clip(text)}
		}
	}
	return "", last
}

// ClipError is Chimege refusing one clip; the meeting goes on without it.
type ClipError struct {
	Status int
	Body   string
}

func (e *ClipError) Error() string { return fmt.Sprintf("chimege %d: %s", e.Status, e.Body) }

func clip(s string) string {
	r := []rune(s)
	if len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}

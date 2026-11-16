// Package paths says where meetctl keeps its state and reads its settings.
//
// Everything meetctl owns lives in ~/.meetctl (override: MEETCTL_HOME):
// downloaded models, saved voices, the running recording's state, and an
// optional env file. Meetings go to ~/meetings (MEETCTL_MEETINGS_DIR).
package paths

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

// Expand replaces a leading ~/ with the home directory.
func Expand(p string) string {
	if p == "~" {
		return home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return p
}

// Home is meetctl's own directory.
func Home() string {
	if d := os.Getenv("MEETCTL_HOME"); d != "" {
		return Expand(d)
	}
	return filepath.Join(home(), ".meetctl")
}

// Models holds the diarization models and, by default, the Whisper model.
func Models() string { return filepath.Join(Home(), "models") }

// Voices holds one JSON voice print per enrolled person.
func Voices() string { return filepath.Join(Home(), "voices") }

// State is the file describing the recording `meetctl start` left running.
func State() string { return filepath.Join(Home(), "current.json") }

// Meetings is where each meeting gets its own folder.
func Meetings() string {
	if d := Setting("MEETCTL_MEETINGS_DIR"); d != "" {
		return Expand(d)
	}
	return filepath.Join(home(), "meetings")
}

// WhisperModel is the ggml Whisper model. MEETCTL_WHISPER_MODEL can point
// at a copy you already have, so the 874 MB file is not kept twice.
func WhisperModel() string {
	if p := Setting("MEETCTL_WHISPER_MODEL"); p != "" {
		return Expand(p)
	}
	return filepath.Join(Models(), "ggml-large-v3-turbo-q8_0.bin")
}

// envFiles are read, in order, for settings and keys not in the
// environment: ~/.meetctl/env, then any files listed (colon separated) in
// MEETCTL_ENV_FILES, from the environment or from ~/.meetctl/env. That
// lets keys stay in a .env you already keep instead of being copied.
// Files are parsed as KEY=VALUE lines, never executed.
func envFiles() []string {
	own := filepath.Join(Home(), "env")
	files := []string{own}
	extra := os.Getenv("MEETCTL_ENV_FILES")
	if extra == "" {
		extra = readKey(own, "MEETCTL_ENV_FILES")
	}
	for _, f := range strings.Split(extra, ":") {
		if f = strings.TrimSpace(f); f != "" {
			files = append(files, Expand(f))
		}
	}
	return files
}

// Setting returns key from the environment, else from the first env file
// that sets it, else "".
func Setting(key string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	for _, f := range envFiles() {
		if v := readKey(f, key); v != "" {
			return v
		}
	}
	return ""
}

func readKey(path, key string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	prefix := key + "="
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		line = strings.TrimPrefix(line, "export ")
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		v := strings.TrimSpace(line[len(prefix):])
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		if v != "" {
			return v
		}
	}
	return ""
}

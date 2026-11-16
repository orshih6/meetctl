// Package voices stores enrolled people's voice prints and matches the
// speakers found in a meeting against them.
package voices

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/orshih6/meetctl/internal/paths"
)

// Profile is one person's voice print.
type Profile struct {
	Name      string    `json:"name"`
	Embedding []float64 `json:"embedding"`
	Created   time.Time `json:"created"`
}

// DefaultThreshold is the lowest cosine similarity accepted as "this is
// that person". Same-voice scores on a laptop mic are usually 0.65+;
// different people usually stay under 0.5 (two synthetic TTS voices over a
// phone line once reached 0.67; the one-name-per-speaker rule covers that),
// and a wrong name is worse than "Speaker 2".
const DefaultThreshold = 0.55

var unsafe = regexp.MustCompile(`[^\p{L}\p{N}_-]+`)

func file(name string) string {
	slug := strings.Trim(unsafe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if slug == "" {
		slug = "voice"
	}
	return filepath.Join(paths.Voices(), slug+".json")
}

// Save stores a profile, replacing any earlier one with the same name.
func Save(p Profile) error {
	if err := os.MkdirAll(paths.Voices(), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(p, "", " ")
	return os.WriteFile(file(p.Name), b, 0o644)
}

// Remove deletes a profile.
func Remove(name string) error {
	err := os.Remove(file(name))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no saved voice called %q", name)
	}
	return err
}

// All loads every saved profile, sorted by name.
func All() ([]Profile, error) {
	matches, _ := filepath.Glob(filepath.Join(paths.Voices(), "*.json"))
	var out []Profile
	for _, m := range matches {
		b, err := os.ReadFile(m)
		if err != nil {
			return nil, err
		}
		var p Profile
		if err := json.Unmarshal(b, &p); err != nil {
			return nil, fmt.Errorf("%s: %w", m, err)
		}
		if len(p.Embedding) > 0 {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Cosine is the cosine similarity of a and b.
func Cosine(a, b []float64) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// Match is one speaker's best identification.
type Match struct {
	Name  string  // "" when nobody matched well enough
	Score float64 // similarity to Name, or the best score seen
}

// Assign gives each speaker (keyed by cluster id) at most one name and
// each name to at most one speaker, best pairs first.
func Assign(speakers map[string][]float64, profiles []Profile, threshold float64) map[string]Match {
	type pair struct {
		spk   string
		name  string
		score float64
	}
	var pairs []pair
	out := map[string]Match{}
	for spk, emb := range speakers {
		out[spk] = Match{}
		for _, p := range profiles {
			s := Cosine(emb, p.Embedding)
			pairs = append(pairs, pair{spk, p.Name, s})
			if s > out[spk].Score {
				out[spk] = Match{Score: s}
			}
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].score > pairs[j].score })
	usedSpk, usedName := map[string]bool{}, map[string]bool{}
	for _, p := range pairs {
		if p.score < threshold || usedSpk[p.spk] || usedName[p.name] {
			continue
		}
		usedSpk[p.spk], usedName[p.name] = true, true
		out[p.spk] = Match{Name: p.name, Score: p.score}
	}
	return out
}

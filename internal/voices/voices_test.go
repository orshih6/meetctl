package voices

import "testing"

func TestAssignOneNamePerSpeaker(t *testing.T) {
	profiles := []Profile{{Name: "Bat", Embedding: []float64{1, 0, 0}}, {Name: "Sarnai", Embedding: []float64{0, 1, 0}}}
	got := Assign(map[string][]float64{
		"0": {0.9, 0.1, 0},  // Bat
		"1": {0.8, 0.3, 0},  // also close to Bat, but Bat is taken
		"2": {0.05, 1, 0.1}, // Sarnai
		"3": {0, 0, 1},      // nobody
	}, profiles, 0.55)
	if got["0"].Name != "Bat" || got["1"].Name != "" || got["2"].Name != "Sarnai" || got["3"].Name != "" {
		t.Fatalf("%+v", got)
	}
}

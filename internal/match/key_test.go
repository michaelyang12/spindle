package match

import (
	"encoding/json"
	"os"
	"testing"
)

func TestKeyVectors(t *testing.T) {
	data, err := os.ReadFile("../../schemas/match-key.vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	type vector struct{ Input, Key string }
	var v struct {
		Version   int      `json:"match_key_version"`
		MatchKey  []vector `json:"match_key"`
		ArtistKey []vector `json:"artist_key"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	if v.Version != KeyVersion || len(v.MatchKey) == 0 || len(v.ArtistKey) == 0 {
		t.Fatalf("vectors: version %d, %d keys, %d artist keys", v.Version, len(v.MatchKey), len(v.ArtistKey))
	}
	for _, c := range v.MatchKey {
		if got := Key(c.Input); got != c.Key {
			t.Errorf("Key(%q) = %q, want %q", c.Input, got, c.Key)
		}
	}
	for _, c := range v.ArtistKey {
		if got := ArtistKey(c.Input); got != c.Key {
			t.Errorf("ArtistKey(%q) = %q, want %q", c.Input, got, c.Key)
		}
	}
}

package plan

import (
	"slices"
	"testing"

	"github.com/michaelyang12/spindle/internal/spotify"
)

func repeat(kind string, n int) []Request {
	out := make([]Request, n)
	for i := range out {
		out[i] = Request{Kind: kind, Playlist: "P"}
	}
	return out
}

// Calls counts what apply sends: a run of deletes (or restores) is one
// request per spotify.MaxLibraryURIs playlists, anything else one each.
func TestCallsBatchesLibraryRuns(t *testing.T) {
	max := spotify.MaxLibraryURIs
	for _, tc := range []struct {
		name string
		reqs []Request
		want int
	}{
		{"none", nil, 0},
		{"one delete", repeat("delete", 1), 1},
		{"a full batch", repeat("delete", max), 1},
		{"65 deletes", repeat("delete", 65), 2},
		{"81 restores", repeat("restore", 2*max+1), 3},
		{"add then 65 deletes", slices.Concat(repeat("add", 1), repeat("delete", 65)), 3},
		{"deletes split by an add", slices.Concat(repeat("delete", 3), repeat("add", 2), repeat("delete", 3)), 4},
		{"deletes then restores", slices.Concat(repeat("delete", 3), repeat("restore", 3)), 2},
		{"no library requests", repeat("add", 5), 5},
	} {
		if got := Calls(tc.reqs); got != tc.want {
			t.Errorf("%s: Calls = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// A stopped apply reports progress in requests: its done index always ends
// a run, so counting the prefix matches what was sent.
func TestCallsOnAppliedPrefix(t *testing.T) {
	reqs := slices.Concat(repeat("add", 1), repeat("delete", 65))
	done := 0
	var sent []int
	for done < len(reqs) {
		done += LibraryRun(reqs, done)
		sent = append(sent, Calls(reqs[:done]))
	}
	if !slices.Equal(sent, []int{1, 2, 3}) {
		t.Fatalf("progress = %v, want [1 2 3]", sent)
	}
}

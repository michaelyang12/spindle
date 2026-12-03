package resolve

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
)

// fakeSearch answers each search query from a table and logs the queries.
type fakeSearch struct {
	results map[string][]spotify.Track
	log     []string
}

func (f *fakeSearch) SearchTracks(_ context.Context, q string, _ int) ([]spotify.Track, error) {
	f.log = append(f.log, q)
	return f.results[q], nil
}

func track(id, name string, artists ...string) spotify.Track {
	t := spotify.Track{ID: id, Name: name, Type: "track", URI: spotify.TrackURI(id), DurationMS: 200000}
	t.Album.ID, t.Album.Name, t.Album.ReleaseDate = "alb"+id, "Album "+id, "2019-05-01"
	for i, a := range artists {
		t.Artists = append(t.Artists, spotify.SimpleArtist{ID: fmt.Sprintf("art%s%d", id, i), Name: a})
	}
	return t
}

func TestSearchScoresResults(t *testing.T) {
	f := &fakeSearch{results: map[string][]spotify.Track{
		`track:"September" artist:"Earth, Wind & Fire"`: {
			track("t0", "September - Single Version", "Earth, Wind & Fire"),
			track("t1", "September", "Fire"),
			track("t2", "September (Live)", "Earth, Wind & Fire"),
			track("t3", "September", "Earth, Wind & Fire"),
			track("t4", "Boogie Wonderland", "Earth, Wind & Fire"),
			{ID: "", Name: "September", IsLocal: true},
		},
	}}
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	got, err := Search(context.Background(), f, "Earth, Wind & Fire - September", map[string]bool{"t3": true}, now)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, s := range got {
		lines = append(lines, fmt.Sprintf("%s %s %.3g %d", s.ID, s.Result.Type, s.Result.Score, *s.SourceRank))
		if s.Source != "spotify" || *s.RetrievedAt != "2026-12-03T15:00:00.000Z" {
			t.Errorf("%s: source %s at %s", s.ID, s.Source, *s.RetrievedAt)
		}
	}
	// t3 is a library candidate already; the local file is not in the
	// catalog. source_rank is the position in Spotify's answer.
	// Fuzzy: 0.2 x shared / union tokens of title and artists (t1 2/5, t4 4/7).
	want := []string{"t0 edition 0.9 0", "t1 fuzzy 0.08 1", "t2 version 0.7 2", "t4 fuzzy 0.114 4"}
	if !slices.Equal(lines, want) {
		t.Fatalf("scored:\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	e := got[0].Entity.(contract.TrackEntity)
	if e.URI != "spotify:track:t0" || e.Artists[0].Name != "Earth, Wind & Fire" || *e.Album.Year != 2019 ||
		*e.DurationMS != 200000 || e.Saved || e.Affinity != nil {
		t.Fatalf("entity = %+v", e)
	}
	if len(f.log) != 1 {
		t.Fatalf("searches = %q", f.log)
	}
}

func TestSearchFallsBackToPlainWords(t *testing.T) {
	f := &fakeSearch{results: map[string][]spotify.Track{"Tycho Awake": {track("a", "Awake", "Tycho")}}}
	got, err := Search(context.Background(), f, "Tycho - Awake", nil, time.Now())
	if err != nil || len(got) != 1 || got[0].Result.Type != "exact" {
		t.Fatalf("got %+v %v", got, err)
	}
	if !slices.Equal(f.log, []string{`track:"Awake" artist:"Tycho"`, "Tycho Awake"}) {
		t.Fatalf("searches = %q", f.log)
	}
	f.log = nil
	if _, err := Search(context.Background(), f, `Say "Hi"`, nil, time.Now()); err != nil || !slices.Equal(f.log, []string{`track:"Say Hi"`}) {
		t.Fatalf("title-only searches = %q %v", f.log, err)
	}
}

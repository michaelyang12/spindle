package cli

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
)

func TestMetaFreshnessFollowsReadsKinds(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	all := []string{"artist_details", "followed_artists", "playlists", "plays", "saved_albums", "saved_tracks", "top"}
	for _, c := range []struct {
		args  []string
		kinds []string // nil: meta.freshness is null
	}{
		{[]string{"top", "artists"}, []string{"top"}},
		{[]string{"playlist", "ls"}, []string{"playlists"}},
		{[]string{"show", "track", "spotify:track:" + fakespotify.TrackKerala}, all},
		{[]string{"profile"}, all},
		{[]string{"sql", "SELECT 1"}, nil},
		{[]string{"vocab", "ls"}, nil},
	} {
		r := e.run(append(c.args, "--json")...)
		if r.code != 0 {
			t.Fatalf("%v: %s", c.args, r.stderr)
		}
		var doc struct {
			Meta struct {
				Freshness *struct {
					Kinds map[string]map[string]any `json:"kinds"`
				} `json:"freshness"`
			} `json:"meta"`
		}
		if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil {
			t.Fatal(err)
		}
		if c.kinds == nil {
			if doc.Meta.Freshness != nil {
				t.Errorf("%v: freshness = %+v, want null", c.args, doc.Meta.Freshness)
			}
			continue
		}
		if doc.Meta.Freshness == nil {
			t.Fatalf("%v: no freshness", c.args)
		}
		var got []string
		for k := range doc.Meta.Freshness.Kinds {
			got = append(got, k)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.kinds) {
			t.Errorf("%v: freshness kinds = %v, want %v", c.args, got, c.kinds)
		}
		for _, k := range got {
			if k != "artist_details" && doc.Meta.Freshness.Kinds[k]["read_at"] == nil {
				t.Errorf("%v: %s read_at is null after a sync", c.args, k)
			}
		}
	}
}

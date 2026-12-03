package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

const albumTexasSun = "4PWBTB6NYSKQwfo79I3prg"

// golden renders a match result as status and one line per candidate:
// rank, match type, score, kind and name.
func golden(t *testing.T, m *contract.MatchResult, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{m.Status}
	for _, c := range m.Candidates.Items {
		var kind, name string
		switch e := c.Entity.(type) {
		case contract.TrackEntity:
			kind, name = "track", e.Name
		case contract.ArtistEntity:
			kind, name = "artist", e.Name
		case contract.AlbumEntity:
			kind, name = "album", e.Name
		case contract.PlaylistRef:
			kind, name = "playlist", e.Name
		}
		lines = append(lines, fmt.Sprintf("%d %s %.3g %s %s", c.Rank, c.MatchType, c.Score, kind, name))
	}
	return strings.Join(lines, "\n")
}

// TestMatchGolden pins the ranking and order of candidate lists: match
// rank, score, saved, affinity, name key, ID (docs/contract/matching.md).
func TestMatchGolden(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	exec(t, db, `UPDATE tracks SET name = 'Kerala (Live)' WHERE id = ?`, fakespotify.TrackBreak)
	exec(t, db, `UPDATE tracks SET name = 'Texas Sun - Remastered 2020' WHERE id = ?`, fakespotify.TrackTexasSun)
	exec(t, db, `UPDATE artists SET name = 'Tyler, The Creator' WHERE id = ?`, fakespotify.ArtistPharoah)
	exec(t, db, `INSERT INTO playlists (id, name, description, owner_id, snapshot_id, managed) VALUES
		('p1', 'Sunday Slow', 'for MARÍA mornings', 'me', 's', 1), ('p2', 'Gone', '', 'me', 's', 0)`)
	exec(t, db, `UPDATE playlists SET removed_at = 'x' WHERE id = 'p2'`)

	for _, c := range []struct {
		query string
		types []string
		want  string
	}{
		{"Bonobo - Kerala", []string{"track"}, "unique\n1 exact 1 track Kerala\n2 version 0.7 track Kerala (Live)"},
		{"Kerala (Live)", []string{"track"}, "unique\n1 exact 1 track Kerala (Live)\n2 version 0.7 track Kerala"},
		// The remaster is an edition; the album of that name is exact.
		// C-Side matches every word through its artist and album.
		{"khruangbin - texas sun", nil, "unique\n1 exact 1 album Texas Sun\n2 edition 0.9 track Texas Sun - Remastered 2020\n3 prefix 0.6 track C-Side"},
		// A comma inside an artist's name is read whole.
		{"Tyler, The Creator - Promises - Movement 1", []string{"track"}, "unique\n1 exact 1 track Promises - Movement 1"},
		// Words across title and artist only make prefix matches.
		{"khruangbin maria", nil, "none\n1 prefix 0.6 track Maria También"},
		{"MARÍA", nil, "none\n1 prefix 0.5 track Maria También"},
		// The artist first; then prefix matches by score (0.4 + 0.2 x
		// query tokens / name tokens), saved first, affinity, name key.
		{"khruangbin", nil, "unique\n1 exact 1 artist Khruangbin\n2 prefix 0.5 track C-Side\n3 prefix 0.5 track Friday Morning\n" +
			"4 prefix 0.5 track Maria También\n5 prefix 0.5 album Texas Sun\n6 prefix 0.45 track Texas Sun - Remastered 2020\n7 prefix 0.45 album Con Todo El Mundo"},
		{"gone", []string{"playlist"}, "none"},
		{"100%", nil, "none"},
		{"sunday slow", nil, "unique\n1 exact 1 playlist Sunday Slow"},
	} {
		m, err := store.Match(ctx, db, c.query, store.MatchOptions{Types: orAll(c.types)})
		got := golden(t, m, err)
		if got != c.want {
			t.Errorf("%q:\n%s\nwant\n%s", c.query, got, c.want)
		}
	}

	// Two tracks of one name by one artist are ambiguous; paging keeps the
	// status, total and order decided over all candidates.
	exec(t, db, `UPDATE tracks SET name = 'Kerala' WHERE id = ?`, fakespotify.TrackBreak)
	m, err := store.Match(ctx, db, "Bonobo - Kerala", store.MatchOptions{Types: []string{"track"}, Limit: 1, Offset: 1})
	if got := golden(t, m, err); got != "ambiguous\n2 exact 1 track Kerala" || m.Candidates.Total != 2 || m.Top != nil || *m.Candidates.Limit != 1 {
		t.Fatalf("paged ambiguous:\n%s %+v", got, m.Candidates)
	}
	// Credits keep their commas and order; the album is the track's.
	m, err = store.Match(ctx, db, fakespotify.TrackPromises, store.MatchOptions{Types: store.FindTypes})
	if err != nil || m.Status != "unique" || m.Top.MatchType != "id" {
		t.Fatalf("by ID: %+v %v", m, err)
	}
	e := m.Top.Entity.(contract.TrackEntity)
	if len(e.Artists) != 2 || e.Artists[1].Name != "Tyler, The Creator" || e.Album == nil || e.Album.ID != fakespotify.AlbumPromises {
		t.Fatalf("entity = %+v", e)
	}
	if m.Query.Interpretations != nil {
		t.Fatalf("an ID query has no interpretations: %+v", m.Query)
	}
}

func orAll(types []string) []string {
	if types == nil {
		return store.FindTypes
	}
	return types
}

package store

import (
	"context"
	"database/sql"
	"fmt"
)

type Counted struct {
	ID     string  `json:"id,omitempty"`
	Name   string  `json:"name"`
	Detail string  `json:"detail,omitempty"`
	Count  float64 `json:"count"`
}

// Profile is the taste summary `spindle profile` prints. Count means the
// rank for TopArtists and TopTracks, the score for Affinity, and a count
// elsewhere.
type Profile struct {
	GeneratedAt   string               `json:"generated_at"`
	LastSync      string               `json:"last_sync,omitempty"`
	SavedTracks   int                  `json:"saved_tracks"`
	SavedAlbums   int                  `json:"saved_albums"`
	Followed      int                  `json:"followed_artists"`
	Playlists     int                  `json:"playlists"`
	Managed       int                  `json:"managed_playlists"`
	Plays         int                  `json:"plays"`
	FirstPlay     string               `json:"first_play,omitempty"`
	Plays7d       int                  `json:"plays_7d"`
	TopArtists    map[string][]Counted `json:"top_artists"`
	TopTracks     []Counted            `json:"top_tracks_short_term"`
	MostSaved     []Counted            `json:"most_saved_artists"`
	Genres        []Counted            `json:"spotify_genres"`
	Decades       []Counted            `json:"decades"`
	RecentSaves   []Counted            `json:"recent_saves"`
	OnRepeat      []Counted            `json:"on_repeat_30d"`
	Affinity      []Counted            `json:"top_affinity"`
	PlaylistSizes []Counted            `json:"playlists_by_size"`
	// Gaps lists missing data and the command that fills it.
	Gaps []string `json:"gaps"`
}

func counted(ctx context.Context, q Querier, query string, args ...any) ([]Counted, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Counted{}
	for rows.Next() {
		var c Counted
		var id, detail sql.NullString
		if err := rows.Scan(&id, &c.Name, &detail, &c.Count); err != nil {
			return nil, err
		}
		c.ID, c.Detail = id.String, detail.String
		out = append(out, c)
	}
	return out, rows.Err()
}

func scalar(ctx context.Context, q Querier, dst any, query string, args ...any) error {
	return q.QueryRowContext(ctx, query, args...).Scan(dst)
}

// BuildProfile gathers the taste-profile figures.
func BuildProfile(ctx context.Context, q Querier, n int) (*Profile, error) {
	p := &Profile{GeneratedAt: Now(), TopArtists: map[string][]Counted{}}
	if n <= 0 {
		n = -1
	}
	var first, lastSync sql.NullString
	steps := []struct {
		dst   any
		query string
	}{
		{&p.SavedTracks, `SELECT count(*) FROM saved_tracks`},
		{&p.SavedAlbums, `SELECT count(*) FROM saved_albums`},
		{&p.Followed, `SELECT count(*) FROM followed_artists`},
		{&p.Playlists, `SELECT count(*) FROM playlists WHERE removed_at IS NULL`},
		{&p.Managed, `SELECT count(*) FROM playlists WHERE removed_at IS NULL AND managed = 1`},
		{&p.Plays, `SELECT count(*) FROM plays`},
		{&first, `SELECT min(played_at) FROM plays`},
		{&p.Plays7d, `SELECT count(*) FROM plays WHERE julianday('now') - julianday(played_at) <= 7`},
		{&lastSync, `SELECT max(value) FROM sync_state WHERE key LIKE 'step.%.ok_at'`},
	}
	for _, s := range steps {
		if err := scalar(ctx, q, s.dst, s.query); err != nil {
			return nil, err
		}
	}
	p.FirstPlay, p.LastSync = first.String, lastSync.String
	var err error
	for _, r := range TopRanges {
		if p.TopArtists[r], err = counted(ctx, q, `SELECT a.id, a.name, NULL, t.rank FROM top_current t JOIN artists a ON a.id = t.item_id
			WHERE t.kind = 'artist' AND t.range = ? ORDER BY t.rank LIMIT ?`, r, n); err != nil {
			return nil, err
		}
	}
	queries := []struct {
		dst   *[]Counted
		query string
	}{
		{&p.TopTracks, `SELECT tr.id, tr.name, ` + TrackArtistsSQL("tr.id") + `, t.rank FROM top_current t JOIN tracks tr ON tr.id = t.item_id
			WHERE t.kind = 'track' AND t.range = 'short_term' ORDER BY t.rank LIMIT ?`},
		{&p.MostSaved, `SELECT a.id, a.name, (SELECT group_concat(value, ', ') FROM json_each(a.genres)), count(*) AS n
			FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id JOIN artists a ON a.id = ta.artist_id
			GROUP BY a.id ORDER BY n DESC, a.name LIMIT ?`},
		{&p.Genres, `SELECT NULL, g.value, NULL, count(*) AS n
			FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id JOIN artists a ON a.id = ta.artist_id, json_each(a.genres) g
			GROUP BY g.value ORDER BY n DESC, g.value LIMIT ?`},
		{&p.Decades, `SELECT NULL, (CAST(substr(al.release_date, 1, 3) AS TEXT) || '0s') AS decade, NULL, count(*) AS n
			FROM saved_tracks s JOIN tracks t ON t.id = s.track_id JOIN albums al ON al.id = t.album_id
			WHERE length(al.release_date) >= 4 GROUP BY decade ORDER BY decade LIMIT ?`},
		{&p.RecentSaves, `SELECT t.id, t.name, ` + TrackArtistsSQL("t.id") + ` || ' (' || substr(s.added_at, 1, 10) || ')', 0
			FROM saved_tracks s JOIN tracks t ON t.id = s.track_id ORDER BY s.added_at DESC LIMIT ?`},
		{&p.OnRepeat, `SELECT t.id, t.name, ` + TrackArtistsSQL("t.id") + `, count(*) AS n
			FROM plays p JOIN tracks t ON t.id = p.track_id WHERE julianday('now') - julianday(p.played_at) <= 30
			GROUP BY t.id ORDER BY n DESC, t.name LIMIT ?`},
		{&p.Affinity, `SELECT t.id, t.name, ` + TrackArtistsSQL("t.id") + `, af.score
			FROM track_affinity af JOIN tracks t ON t.id = af.track_id ORDER BY af.score DESC, t.name LIMIT ?`},
		{&p.PlaylistSizes, `SELECT p.id, p.name, CASE WHEN p.managed = 1 THEN 'managed' END,
			(SELECT count(*) FROM playlist_current c WHERE c.playlist_id = p.id) AS n
			FROM playlists p WHERE p.removed_at IS NULL ORDER BY n DESC, p.name LIMIT ?`},
	}
	for _, s := range queries {
		if *s.dst, err = counted(ctx, q, s.query, n); err != nil {
			return nil, err
		}
	}
	if p.Gaps, err = gaps(ctx, q, p); err != nil {
		return nil, err
	}
	return p, nil
}

func gaps(ctx context.Context, q Querier, p *Profile) ([]string, error) {
	out := []string{}
	if p.SavedTracks == 0 && p.Playlists == 0 {
		out = append(out, "library is empty: run spindle sync")
	}
	if p.Plays == 0 {
		out = append(out, "no plays recorded: run spindle sync --only plays, and spindle schedule install so hourly syncs keep them (Spotify only exposes the last 50)")
	}
	var tops, withGenres, artists, pending int
	err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM top_items),
		(SELECT count(*) FROM artists WHERE genres <> '[]'),
		(SELECT count(*) FROM artists),
		(SELECT count(*) FROM artists WHERE raw IS NULL)`).Scan(&tops, &withGenres, &artists, &pending)
	if err != nil {
		return nil, err
	}
	if tops == 0 {
		out = append(out, "no top artists or tracks: run spindle sync --only top --full")
	}
	if artists > 0 && withGenres == 0 {
		out = append(out, "Spotify returned no genres for any artist, so genre sections are empty")
	}
	if pending > 0 {
		out = append(out, fmt.Sprintf("%d artists not looked up yet (genres): later syncs fetch them, or run spindle sync --only library --artist-lookups %d", pending, pending))
	}
	return out, nil
}

package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// ProfileItem is one entry of a profile section. Rank is set for top items,
// Count for counted sections (zero included), Score for affinity and tags,
// SavedAt for recent saves, NotedAt for notes.
type ProfileItem struct {
	ID      string  `json:"id,omitempty"`
	Name    string  `json:"name"`
	Detail  string  `json:"detail,omitempty"`
	Rank    int     `json:"rank,omitempty"`
	Count   *int    `json:"count,omitempty"`
	Score   float64 `json:"score,omitempty"`
	SavedAt string  `json:"saved_at,omitempty"`
	NotedAt string  `json:"noted_at,omitempty"`
}

// Section is a ranked list cut to the requested size; Total is its full
// length.
type Section struct {
	Items []ProfileItem `json:"items"`
	Total int           `json:"total"`
}

// Profile is the taste summary `spindle profile` prints.
type Profile struct {
	GeneratedAt string             `json:"generated_at"`
	LastSync    string             `json:"last_sync,omitempty"`
	SavedTracks int                `json:"saved_tracks"`
	SavedAlbums int                `json:"saved_albums"`
	Followed    int                `json:"followed_artists"`
	Playlists   int                `json:"playlists"`
	Managed     int                `json:"managed_playlists"`
	Plays       int                `json:"plays"`
	FirstPlay   string             `json:"first_play,omitempty"`
	Plays7d     int                `json:"plays_7d"`
	TopArtists  map[string]Section `json:"top_artists"`
	TopTracks   map[string]Section `json:"top_tracks"`
	MostLiked   Section            `json:"most_liked_artists"`
	Judged      Section            `json:"your_tags"`
	// Notes are the newest notes: ID is the subject (track:<id>), Name the
	// note, Detail the subject's type and name.
	Notes       Section     `json:"your_notes"`
	TagCoverage TagCoverage `json:"tag_coverage"`
	// Genres counts liked songs per genre: genre tags on the song or its
	// artists, and Spotify genres of its artists.
	Genres        Section   `json:"genres"`
	Decades       Section   `json:"decades"`
	RecentSaves   Section   `json:"recent_saves"`
	OnRepeat      Section   `json:"on_repeat_30d"`
	Affinity      Section   `json:"top_affinity"`
	PlaylistSizes Section   `json:"playlists_by_size"`
	PlayGaps      []PlayGap `json:"play_gaps_30d"`
	// Gaps lists missing data, and the command that fills it when there is
	// one.
	Gaps []string `json:"gaps"`
}

// TagCoverage counts liked songs carrying a tag of each kind (their own
// tags; artist and album tags are not inherited).
type TagCoverage struct {
	LikedSongs int `json:"liked_songs"`
	Tagged     int `json:"tagged"`
	Mood       int `json:"mood"`
	Energy     int `json:"energy"`
	Context    int `json:"context"`
	Genre      int `json:"genre"`
	// Subjects counts everything tagged, of any type; ByType splits it by
	// subject type.
	Subjects int            `json:"subjects"`
	ByType   map[string]int `json:"subjects_by_type"`
}

type valueKind int

const (
	asRank valueKind = iota
	asCount
	asScore
	asSavedAt
	asNotedAt
)

// section runs countQuery for the total and listQuery (columns: id, name,
// detail, value) for up to n items; args are shared, n is appended.
func section(ctx context.Context, q Querier, kind valueKind, countQuery, listQuery string, n int, args ...any) (Section, error) {
	s := Section{Items: []ProfileItem{}}
	if err := q.QueryRowContext(ctx, countQuery, args...).Scan(&s.Total); err != nil {
		return s, err
	}
	rows, err := q.QueryContext(ctx, listQuery, append(args, n)...)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var it ProfileItem
		var id, detail sql.NullString
		var value any
		if err := rows.Scan(&id, &it.Name, &detail, &value); err != nil {
			return s, err
		}
		it.ID, it.Detail = id.String, detail.String
		switch kind {
		case asRank:
			it.Rank = int(toFloat(value))
		case asCount:
			n := int(toFloat(value))
			it.Count = &n
		case asScore:
			it.Score = toFloat(value)
		case asSavedAt:
			it.SavedAt, _ = value.(string)
		case asNotedAt:
			it.NotedAt, _ = value.(string)
		}
		s.Items = append(s.Items, it)
	}
	return s, rows.Err()
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case int64:
		return float64(x)
	case float64:
		return x
	}
	return 0
}

// BuildProfile gathers the taste-profile figures, up to n entries per
// section (all when n <= 0). Decades are always complete.
func BuildProfile(ctx context.Context, q Querier, n int) (*Profile, error) {
	p := &Profile{GeneratedAt: Now(), TopArtists: map[string]Section{}, TopTracks: map[string]Section{}}
	if n <= 0 {
		n = -1
	}
	var first, lastSync sql.NullString
	for _, s := range []struct {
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
	} {
		if err := q.QueryRowContext(ctx, s.query).Scan(s.dst); err != nil {
			return nil, err
		}
	}
	p.FirstPlay, p.LastSync = first.String, lastSync.String
	var err error
	for _, r := range TopRanges {
		if p.TopArtists[r], err = section(ctx, q, asRank,
			`SELECT count(*) FROM top_current t JOIN artists a ON a.id = t.item_id WHERE t.kind = 'artist' AND t.range = ?`,
			`SELECT a.id, a.name, `+artistTagsSQL+`, t.rank FROM top_current t JOIN artists a ON a.id = t.item_id
			WHERE t.kind = 'artist' AND t.range = ? ORDER BY t.rank LIMIT ?`, n, r); err != nil {
			return nil, err
		}
		if p.TopTracks[r], err = section(ctx, q, asRank,
			`SELECT count(*) FROM top_current t JOIN tracks tr ON tr.id = t.item_id WHERE t.kind = 'track' AND t.range = ?`,
			`SELECT tr.id, tr.name, `+TrackArtistsSQL("tr.id")+`, t.rank FROM top_current t JOIN tracks tr ON tr.id = t.item_id
			WHERE t.kind = 'track' AND t.range = ? ORDER BY t.rank LIMIT ?`, n, r); err != nil {
			return nil, err
		}
	}
	for _, s := range []struct {
		dst          *Section
		kind         valueKind
		count, query string
		limit        int
	}{
		{&p.MostLiked, asCount,
			`SELECT count(DISTINCT ta.artist_id) FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id`,
			`SELECT a.id, a.name, ` + artistTagsSQL + `, count(*) AS n
			FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id JOIN artists a ON a.id = ta.artist_id
			GROUP BY a.id ORDER BY n DESC, a.name, a.id LIMIT ?`, n},
		{&p.Judged, asCount,
			`SELECT count(DISTINCT tag) FROM current_tags`,
			`SELECT NULL, tag, kind || ': ' || group_concat(n || ' ' || subject_type || CASE WHEN n > 1 THEN 's' ELSE '' END, ', '), sum(n) AS total
			FROM (SELECT tag, kind, subject_type, count(*) AS n FROM current_tags GROUP BY tag, subject_type ORDER BY tag, n DESC, subject_type)
			GROUP BY tag ORDER BY total DESC, tag LIMIT ?`, n},
		{&p.Notes, asNotedAt,
			`SELECT count(*) FROM judgments WHERE op = 'note'`,
			`SELECT j.subject_type || ':' || j.subject_id, j.note, j.subject_type || ' ' || coalesce(CASE j.subject_type
				WHEN 'track' THEN (SELECT coalesce(` + TrackArtistsSQL("t.id") + ` || ' - ', '') || t.name FROM tracks t WHERE t.id = j.subject_id)
				WHEN 'artist' THEN (SELECT name FROM artists WHERE id = j.subject_id)
				WHEN 'album' THEN (SELECT name FROM albums WHERE id = j.subject_id)
				WHEN 'playlist' THEN (SELECT name FROM playlists WHERE id = j.subject_id) END, j.subject_id), j.created_at
			FROM judgments j WHERE j.op = 'note' ORDER BY j.id DESC LIMIT ?`, n},
		{&p.Genres, asCount,
			likedGenresSQL + ` SELECT count(DISTINCT genre) FROM lg`,
			likedGenresSQL + ` SELECT NULL, genre, NULL, count(*) AS n FROM lg GROUP BY genre ORDER BY n DESC, genre LIMIT ?`, n},
		{&p.Decades, asCount,
			`SELECT count(DISTINCT substr(al.release_date, 1, 3)) FROM saved_tracks s JOIN tracks t ON t.id = s.track_id
			JOIN albums al ON al.id = t.album_id WHERE length(al.release_date) >= 4`,
			`SELECT NULL, substr(al.release_date, 1, 3) || '0s' AS decade, NULL, count(*)
			FROM saved_tracks s JOIN tracks t ON t.id = s.track_id JOIN albums al ON al.id = t.album_id
			WHERE length(al.release_date) >= 4 GROUP BY decade ORDER BY decade LIMIT ?`, -1},
		{&p.RecentSaves, asSavedAt,
			`SELECT count(*) FROM saved_tracks`,
			`SELECT t.id, t.name, ` + TrackArtistsSQL("t.id") + `, s.added_at
			FROM saved_tracks s JOIN tracks t ON t.id = s.track_id ORDER BY s.added_at DESC, t.id LIMIT ?`, n},
		{&p.OnRepeat, asCount,
			`SELECT count(DISTINCT track_id) FROM plays WHERE julianday('now') - julianday(played_at) <= 30`,
			`SELECT t.id, t.name, ` + TrackArtistsSQL("t.id") + `, count(*) AS n
			FROM plays p JOIN tracks t ON t.id = p.track_id WHERE julianday('now') - julianday(p.played_at) <= 30
			GROUP BY t.id ORDER BY n DESC, t.name, t.id LIMIT ?`, n},
		{&p.Affinity, asScore,
			`SELECT count(*) FROM track_affinity WHERE score > 0`,
			`SELECT t.id, t.name, ` + TrackArtistsSQL("t.id") + `, af.score
			FROM track_affinity af JOIN tracks t ON t.id = af.track_id WHERE af.score > 0 ORDER BY af.score DESC, t.name, t.id LIMIT ?`, n},
		{&p.PlaylistSizes, asCount,
			`SELECT count(*) FROM playlists WHERE removed_at IS NULL`,
			`SELECT p.id, p.name, CASE WHEN p.managed = 1 THEN 'managed' END,
			(SELECT count(*) FROM playlist_current c WHERE c.playlist_id = p.id) AS n
			FROM playlists p WHERE p.removed_at IS NULL ORDER BY n DESC, p.name, p.id LIMIT ?`, n},
	} {
		if *s.dst, err = section(ctx, q, s.kind, s.count, s.query, s.limit); err != nil {
			return nil, err
		}
	}
	c := &p.TagCoverage
	if err := q.QueryRowContext(ctx, `WITH ct AS MATERIALIZED (SELECT subject_type, subject_id, kind FROM current_tags),
			liked AS (SELECT s.track_id, (SELECT group_concat(DISTINCT ct.kind) FROM ct WHERE ct.subject_type = 'track' AND ct.subject_id = s.track_id) AS kinds
				FROM saved_tracks s)
		SELECT count(*), count(kinds), count(CASE WHEN instr(kinds, 'mood') THEN 1 END), count(CASE WHEN instr(kinds, 'energy') THEN 1 END),
			count(CASE WHEN instr(kinds, 'context') THEN 1 END), count(CASE WHEN instr(kinds, 'genre') THEN 1 END),
			(SELECT count(*) FROM (SELECT DISTINCT subject_type, subject_id FROM ct))
		FROM liked`).Scan(&c.LikedSongs, &c.Tagged, &c.Mood, &c.Energy, &c.Context, &c.Genre, &c.Subjects); err != nil {
		return nil, err
	}
	c.ByType = map[string]int{}
	for _, t := range SubjectTypes {
		c.ByType[t] = 0
	}
	rows, err := q.QueryContext(ctx, `SELECT subject_type, count(DISTINCT subject_id) FROM current_tags GROUP BY subject_type`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var typ string
		var n int
		if err := rows.Scan(&typ, &n); err != nil {
			rows.Close()
			return nil, err
		}
		c.ByType[typ] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	gaps, err := PlayGaps(ctx, q)
	if err != nil {
		return nil, err
	}
	cutoff := time.Now().Add(-30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	p.PlayGaps = []PlayGap{}
	for _, g := range gaps {
		if g.DetectedAt >= cutoff {
			p.PlayGaps = append(p.PlayGaps, g)
		}
	}
	if p.Gaps, err = profileGaps(ctx, q, p); err != nil {
		return nil, err
	}
	return p, nil
}

// DefaultArtistLookups is sync's per-run artist lookup budget; messages here
// cite it.
const DefaultArtistLookups = 100

// likedGenresSQL defines lg: one row per liked song and genre, from genre
// tags on the song or any of its artists and from its artists' Spotify
// genres.
const likedGenresSQL = `WITH lg AS (
	SELECT s.track_id, lower(g.value) AS genre FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id
		JOIN artists a ON a.id = ta.artist_id, json_each(a.genres) g
	UNION SELECT s.track_id, c.tag FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id
		JOIN current_tags c ON c.subject_type = 'artist' AND c.subject_id = ta.artist_id AND c.kind = 'genre'
	UNION SELECT s.track_id, c.tag FROM saved_tracks s
		JOIN current_tags c ON c.subject_type = 'track' AND c.subject_id = s.track_id AND c.kind = 'genre')`

func profileGaps(ctx context.Context, q Querier, p *Profile) ([]string, error) {
	out := []string{}
	if p.SavedTracks == 0 && p.Playlists == 0 {
		out = append(out, "library is empty: run spindle sync")
	}
	if p.Plays == 0 {
		out = append(out, "no plays recorded: run spindle sync --only plays, and spindle schedule install so hourly syncs keep them (Spotify only exposes the last 50)")
	}
	if p.TagCoverage.Subjects == 0 && p.SavedTracks > 0 {
		out = append(out, "nothing tagged yet: see the vocabulary with spindle vocab ls, then spindle tag add or spindle tag apply")
	}
	if len(p.PlayGaps) > 0 {
		out = append(out, fmt.Sprintf("plays may have been lost %d time(s) in the last 30 days (50 or more between syncs), so play counts may be low: sync more often", len(p.PlayGaps)))
	}
	rows, err := q.QueryContext(ctx, `SELECT kind, range, size FROM top_captures c
		WHERE captured_at = (SELECT max(captured_at) FROM top_captures WHERE kind = c.kind AND range = c.range)`)
	if err != nil {
		return nil, err
	}
	seen := map[string]int{}
	for rows.Next() {
		var kind, rng string
		var size int
		if err := rows.Scan(&kind, &rng, &size); err != nil {
			rows.Close()
			return nil, err
		}
		seen[kind+"/"+rng] = size
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(seen) == 0 {
		out = append(out, "no top artists or tracks: run spindle sync --only top --full")
	} else {
		for _, kind := range []string{"artist", "track"} {
			for _, r := range TopRanges {
				if size, ok := seen[kind+"/"+r]; ok && size == 0 {
					out = append(out, fmt.Sprintf("Spotify has no top %ss for %s yet", kind, r))
				}
			}
		}
	}
	empty, err := GenresLookEmpty(ctx, q)
	if err != nil {
		return nil, err
	}
	pending, err := countArtistsToFetch(ctx, q)
	if err != nil {
		return nil, err
	}
	switch {
	case empty:
		out = append(out, "Spotify returns no genres for artists (development mode), so sync has stopped looking artists up; genres come only from genre tags (spindle vocab ls, then spindle tag apply)")
	case pending > 0:
		out = append(out, fmt.Sprintf("%d artists not looked up yet (genres); each sync looks up %d", pending, DefaultArtistLookups))
	}
	return out, nil
}

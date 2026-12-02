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
	Tags        Section            `json:"lastfm_tags"`
	Judged      Section            `json:"your_tags"`
	// Notes are the newest notes: ID is the subject (track:<id>), Name the
	// note, Detail the subject's type and name.
	Notes         Section     `json:"your_notes"`
	TagCoverage   TagCoverage `json:"tag_coverage"`
	Genres        Section     `json:"spotify_genres"`
	Decades       Section     `json:"decades"`
	RecentSaves   Section     `json:"recent_saves"`
	OnRepeat      Section     `json:"on_repeat_30d"`
	Affinity      Section     `json:"top_affinity"`
	PlaylistSizes Section     `json:"playlists_by_size"`
	PlayGaps      []PlayGap   `json:"play_gaps_30d"`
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
			`SELECT count(*) FROM top_current WHERE kind = 'artist' AND range = ?`,
			`SELECT a.id, a.name, `+artistTagsSQL+`, t.rank FROM top_current t JOIN artists a ON a.id = t.item_id
			WHERE t.kind = 'artist' AND t.range = ? ORDER BY t.rank LIMIT ?`, n, r); err != nil {
			return nil, err
		}
		if p.TopTracks[r], err = section(ctx, q, asRank,
			`SELECT count(*) FROM top_current WHERE kind = 'track' AND range = ?`,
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
			GROUP BY a.id ORDER BY n DESC, a.name LIMIT ?`, n},
		{&p.Tags, asScore,
			`SELECT count(DISTINCT t.tag) FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id AND ta.position = 0
			JOIN artists a ON a.id = ta.artist_id JOIN artist_tags t ON t.artist_key = a.name_key`,
			`SELECT NULL, t.tag, NULL, round(sum(t.count / 100.0), 1) AS n
			FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id AND ta.position = 0
			JOIN artists a ON a.id = ta.artist_id JOIN artist_tags t ON t.artist_key = a.name_key
			GROUP BY t.tag ORDER BY n DESC, t.tag LIMIT ?`, n},
		{&p.Judged, asCount,
			`SELECT count(DISTINCT tag) FROM current_tags`,
			`SELECT NULL, tag, kind || ': ' || group_concat(n || ' ' || subject_type || CASE WHEN n > 1 THEN 's' ELSE '' END, ', '), sum(n) AS total
			FROM (SELECT tag, kind, subject_type, count(*) AS n FROM current_tags GROUP BY tag, subject_type ORDER BY tag, n DESC)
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
			`SELECT count(DISTINCT g.value) FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id
			JOIN artists a ON a.id = ta.artist_id, json_each(a.genres) g`,
			`SELECT NULL, g.value, NULL, count(*) AS n
			FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id JOIN artists a ON a.id = ta.artist_id, json_each(a.genres) g
			GROUP BY g.value ORDER BY n DESC, g.value LIMIT ?`, n},
		{&p.Decades, asCount,
			`SELECT count(DISTINCT substr(al.release_date, 1, 3)) FROM saved_tracks s JOIN tracks t ON t.id = s.track_id
			JOIN albums al ON al.id = t.album_id WHERE length(al.release_date) >= 4`,
			`SELECT NULL, substr(al.release_date, 1, 3) || '0s' AS decade, NULL, count(*)
			FROM saved_tracks s JOIN tracks t ON t.id = s.track_id JOIN albums al ON al.id = t.album_id
			WHERE length(al.release_date) >= 4 GROUP BY decade ORDER BY decade LIMIT ?`, -1},
		{&p.RecentSaves, asSavedAt,
			`SELECT count(*) FROM saved_tracks`,
			`SELECT t.id, t.name, ` + TrackArtistsSQL("t.id") + `, s.added_at
			FROM saved_tracks s JOIN tracks t ON t.id = s.track_id ORDER BY s.added_at DESC LIMIT ?`, n},
		{&p.OnRepeat, asCount,
			`SELECT count(DISTINCT track_id) FROM plays WHERE julianday('now') - julianday(played_at) <= 30`,
			`SELECT t.id, t.name, ` + TrackArtistsSQL("t.id") + `, count(*) AS n
			FROM plays p JOIN tracks t ON t.id = p.track_id WHERE julianday('now') - julianday(p.played_at) <= 30
			GROUP BY t.id ORDER BY n DESC, t.name LIMIT ?`, n},
		{&p.Affinity, asScore,
			`SELECT count(*) FROM track_affinity WHERE score > 0`,
			`SELECT t.id, t.name, ` + TrackArtistsSQL("t.id") + `, af.score
			FROM track_affinity af JOIN tracks t ON t.id = af.track_id WHERE af.score > 0 ORDER BY af.score DESC, t.name LIMIT ?`, n},
		{&p.PlaylistSizes, asCount,
			`SELECT count(*) FROM playlists WHERE removed_at IS NULL`,
			`SELECT p.id, p.name, CASE WHEN p.managed = 1 THEN 'managed' END,
			(SELECT count(*) FROM playlist_current c WHERE c.playlist_id = p.id) AS n
			FROM playlists p WHERE p.removed_at IS NULL ORDER BY n DESC, p.name LIMIT ?`, n},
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

// Per-run lookup budgets; sync uses these defaults and messages here cite
// them.
const (
	DefaultArtistLookups = 100
	DefaultTagLookups    = 300
)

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
		out = append(out, "Spotify returns no genres for artists (development mode), so sync has stopped looking artists up; genres come from Last.fm tags")
	case pending > 0:
		out = append(out, fmt.Sprintf("%d artists not looked up yet (genres); each sync looks up %d", pending, DefaultArtistLookups))
	}
	var artists, tagged int
	if err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM artists), (SELECT count(DISTINCT artist_key) FROM artist_tags)`).Scan(&artists, &tagged); err != nil {
		return nil, err
	}
	untagged, _, err := CountUntagged(ctx, q)
	if err != nil {
		return nil, err
	}
	switch {
	case artists > 0 && tagged == 0:
		out = append(out, "no Last.fm tags (the main genre source): spindle config set lastfm_api_key <key>, then spindle sync --only tags")
	case untagged > 0:
		out = append(out, fmt.Sprintf("%d artists not tagged yet; each sync tags up to %d", untagged, DefaultTagLookups))
	}
	return out, nil
}

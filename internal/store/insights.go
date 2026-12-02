package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

type TopEntry struct {
	Rank     int    `json:"rank"`
	ID       string `json:"id"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
	Detail   string `json:"detail"`
	PrevRank *int   `json:"prev_rank"`
	New      bool   `json:"new"`
}

type TopList struct {
	Kind       string `json:"kind"`
	Range      string `json:"range"`
	CapturedAt string `json:"captured_at,omitempty"`
	// PrevCapturedAt is the capture that PrevRank and New compare against.
	PrevCapturedAt string `json:"prev_captured_at,omitempty"`
	Note           string `json:"note,omitempty"`
	List[TopEntry]
}

// TopItems returns the latest capture of top artists or tracks for a range,
// with each item's rank in the capture before it.
func TopItems(ctx context.Context, q Querier, kind, rng string, limit int, hint string) (*TopList, error) {
	out := &TopList{Kind: kind, Range: rng}
	var latest, prev sql.NullString
	err := q.QueryRowContext(ctx, `SELECT max(captured_at),
			(SELECT max(captured_at) FROM top_captures WHERE kind = ?1 AND range = ?2
			 AND captured_at < (SELECT max(captured_at) FROM top_captures WHERE kind = ?1 AND range = ?2))
		FROM top_captures WHERE kind = ?1 AND range = ?2`, kind, rng).Scan(&latest, &prev)
	if err != nil {
		return nil, err
	}
	out.CapturedAt, out.PrevCapturedAt = latest.String, prev.String
	name, detail := `a.name`, artistTagsSQL
	join := `JOIN artists a ON a.id = t.item_id`
	if kind == "track" {
		name, detail = `tr.name`, `coalesce(`+TrackArtistsSQL("tr.id")+`, '')`
		join = `JOIN tracks tr ON tr.id = t.item_id`
	}
	var total int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM top_items WHERE kind = ? AND range = ? AND captured_at = ?`,
		kind, rng, latest.String).Scan(&total); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT t.rank, t.item_id, `+name+`, `+detail+`,
			(SELECT p.rank FROM top_items p WHERE p.kind = t.kind AND p.range = t.range AND p.captured_at = ?3 AND p.item_id = t.item_id)
		FROM top_items t `+join+`
		WHERE t.kind = ?1 AND t.range = ?2 AND t.captured_at = ?4 ORDER BY t.rank LIMIT ?5`,
		kind, rng, prev.String, latest.String, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []TopEntry
	for rows.Next() {
		var e TopEntry
		var pr sql.NullInt64
		if err := rows.Scan(&e.Rank, &e.ID, &e.Name, &e.Detail, &pr); err != nil {
			return nil, err
		}
		if pr.Valid {
			r := int(pr.Int64)
			e.PrevRank = &r
		}
		e.New = prev.Valid && !pr.Valid
		e.URI = "spotify:" + kind + ":" + e.ID
		items = append(items, e)
	}
	out.List = NewList(items, total, hint)
	return out, rows.Err()
}

type TagList struct {
	Range string `json:"range"`
	// CapturedAt is the top-artists capture the tags are computed from.
	CapturedAt string `json:"captured_at,omitempty"`
	// Artists is how many top artists that capture holds.
	Artists int    `json:"top_artists"`
	Note    string `json:"note,omitempty"`
	List[TagScore]
}

type TagScore struct {
	Tag     string  `json:"tag"`
	Score   float64 `json:"score"`
	Artists int     `json:"artists"`
	Example string  `json:"example_artists"`
	// Sources are where the tag came from: "lastfm", "spotify" or both.
	Sources []string `json:"sources"`
}

// artistTagsSQL gives the top three tags of artist alias a: Last.fm tags if
// stored, else Spotify genres.
const artistTagsSQL = `coalesce((SELECT group_concat(tag, ', ') FROM (SELECT tag FROM artist_tags WHERE artist_key = a.name_key ORDER BY rank LIMIT 3)),
	(SELECT group_concat(value, ', ') FROM (SELECT value FROM json_each(a.genres) LIMIT 3)), '')`

// TopTags scores tags over the latest top artists for a range: each artist
// contributes (51 - rank) / 50 times the tag's weight, which is count/100 for
// Last.fm tags and 1 for Spotify genres (the larger when both name a tag).
func TopTags(ctx context.Context, q Querier, rng string, limit int, hint string) (*TagList, error) {
	out := &TagList{Range: rng}
	var latest sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT max(captured_at) FROM top_captures WHERE kind = 'artist' AND range = ?`, rng).Scan(&latest); err != nil {
		return nil, err
	}
	out.CapturedAt = latest.String
	if err := q.QueryRowContext(ctx, `SELECT coalesce(max(size), 0) FROM top_captures WHERE kind = 'artist' AND range = ? AND captured_at = ?`,
		rng, latest.String).Scan(&out.Artists); err != nil {
		return nil, err
	}
	list, err := topTags(ctx, q, rng, limit, hint)
	out.List = list
	return out, err
}

func topTags(ctx context.Context, q Querier, rng string, limit int, hint string) (List[TagScore], error) {
	const base = `WITH ta AS (SELECT item_id AS artist_id, rank, (51 - rank) / 50.0 AS w FROM top_current WHERE kind = 'artist' AND range = ?1),
		raw AS (
			SELECT ta.artist_id, ta.rank, ta.w AS w, lower(j.value) AS tag, 'spotify' AS src
			FROM ta JOIN artists a ON a.id = ta.artist_id, json_each(a.genres) j
			UNION ALL
			SELECT ta.artist_id, ta.rank, ta.w * t.count / 100.0, t.tag, 'lastfm'
			FROM ta JOIN artists a ON a.id = ta.artist_id JOIN artist_tags t ON t.artist_key = a.name_key),
		g AS (SELECT artist_id, min(rank) AS rank, max(w) AS w, tag, group_concat(DISTINCT src) AS src FROM raw GROUP BY artist_id, tag)`
	var total int
	if err := q.QueryRowContext(ctx, base+` SELECT count(DISTINCT tag) FROM g`, rng).Scan(&total); err != nil {
		return List[TagScore]{}, err
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, base+` SELECT tag, round(sum(w), 2) AS score, count(*),
			(SELECT group_concat(name, ', ' ORDER BY rank) FROM
				(SELECT a.name, g2.rank FROM g g2 JOIN artists a ON a.id = g2.artist_id WHERE g2.tag = g.tag ORDER BY g2.rank LIMIT 3)),
			trim(CASE WHEN max(instr(src, 'lastfm')) > 0 THEN 'lastfm' ELSE '' END ||
				CASE WHEN max(instr(src, 'spotify')) > 0 THEN ',spotify' ELSE '' END, ',')
		FROM g GROUP BY tag ORDER BY score DESC, tag LIMIT ?2`, rng, limit)
	if err != nil {
		return List[TagScore]{}, err
	}
	defer rows.Close()
	var items []TagScore
	for rows.Next() {
		var t TagScore
		var sources string
		if err := rows.Scan(&t.Tag, &t.Score, &t.Artists, &t.Example, &sources); err != nil {
			return List[TagScore]{}, err
		}
		t.Sources = strings.Split(sources, ",")
		items = append(items, t)
	}
	return NewList(items, total, hint), rows.Err()
}

type FindResult struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	URI  string `json:"uri"`
	Name string `json:"name"`
	// Artists are a track's or album's artists in credit order.
	Artists []Ref `json:"artists,omitempty"`
	// Album is a track's album.
	Album *Ref `json:"album,omitempty"`
	// Detail is one line of context. For tracks and albums it repeats the
	// artists and album as text ("Caribou / Suddenly"); it is kept for older
	// readers, and Artists and Album are the fields to match on.
	Detail string `json:"detail"`
	// Extra is the context Artists and Album do not hold, for the table:
	// an album's year and whether it is saved, an artist's saved tracks, a
	// playlist's size. Empty for tracks.
	Extra string  `json:"-"`
	Score float64 `json:"score"`
}

// FindTypes are the kinds of things Find searches, in display order.
var FindTypes = []string{"track", "artist", "album", "playlist"}

// matchAll builds a condition requiring every word to match at least one of
// the given SQL expressions (case- and accent-insensitive per fold).
func matchAll(words []string, exprs ...string) (string, []any) {
	if len(words) == 0 {
		return "1", nil
	}
	var parts []string
	var args []any
	for _, w := range words {
		ors := make([]string, len(exprs))
		for i, e := range exprs {
			ors[i] = strings.ReplaceAll(e, "?", `fold(?) ESCAPE '\'`)
			args = append(args, likePattern(w))
		}
		parts = append(parts, "("+strings.Join(ors, " OR ")+")")
	}
	return strings.Join(parts, " AND "), args
}

// creditsJSON is a JSON array of {id, name} for the artists credited on a
// track or album, in credit order.
func creditsJSON(table, key, idExpr string) string {
	return `coalesce((SELECT json_group_array(json_object('id', ar.id, 'name', ar.name) ORDER BY x.position) FROM ` + table +
		` x JOIN artists ar ON ar.id = x.artist_id WHERE x.` + key + ` = ` + idExpr + `), '[]')`
}

func creditMatch(table, key, idExpr string) string {
	return `EXISTS (SELECT 1 FROM ` + table + ` x JOIN artists ar ON ar.id = x.artist_id WHERE x.` + key + ` = ` + idExpr + ` AND fold(ar.name) LIKE ?)`
}

// Find searches the local library. Every word must match the item's name or
// a related name (a track's artists and album, an album's artists, a
// playlist's description). Within a type, tracks rank by affinity, artists
// by saved tracks, albums saved first, playlists managed first. When more
// matches exist than limit, the shown rows are shared fairly across types.
func Find(ctx context.Context, q Querier, words, types []string, limit int, hint string) (List[FindResult], error) {
	// Punctuation-only words such as the "-" in "artist - title" match
	// nothing useful, unless the whole query is punctuation (the band !!!).
	if real := slices.DeleteFunc(slices.Clone(words), func(w string) bool {
		return !strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) })
	}); len(real) > 0 {
		words = real
	}
	var uniq []string
	for _, t := range types {
		if !slices.Contains(uniq, t) {
			uniq = append(uniq, t)
		}
	}
	types = uniq
	per := map[string][]FindResult{}
	total := 0
	for _, typ := range types {
		var where, from, list string
		var args []any
		switch typ {
		case "track":
			where, args = matchAll(words, `fold(t.name) LIKE ?`, `fold(al.name) LIKE ?`, creditMatch("track_artists", "track_id", "t.id"))
			from = ` FROM tracks t LEFT JOIN albums al ON al.id = t.album_id WHERE ` + where
			list = `SELECT 'track', t.id, t.name, coalesce(` + TrackArtistsSQL("t.id") + `, '') || ' / ' || coalesce(al.name, ''), '',
				` + creditsJSON("track_artists", "track_id", "t.id") + `, al.id, al.name,
				coalesce((SELECT score FROM track_affinity af WHERE af.track_id = t.id), 0) AS score` + from + ` ORDER BY score DESC, t.name LIMIT ?`
		case "artist":
			where, args = matchAll(words, `fold(a.name) LIKE ?`)
			from = ` FROM artists a WHERE ` + where
			list = `SELECT 'artist', a.id, a.name, d, d, '[]', NULL, NULL, n + f AS score
				FROM (SELECT *, n || ' saved tracks' || CASE WHEN f THEN ', followed' ELSE '' END AS d
				FROM (SELECT a.id, a.name,
					(SELECT count(*) FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id WHERE ta.artist_id = a.id) AS n,
					EXISTS (SELECT 1 FROM followed_artists f WHERE f.artist_id = a.id) AS f` + from + `)) a ORDER BY score DESC, a.name LIMIT ?`
		case "album":
			where, args = matchAll(words, `fold(al.name) LIKE ?`, creditMatch("album_artists", "album_id", "al.id"))
			from = ` FROM albums al LEFT JOIN saved_albums sa ON sa.album_id = al.id WHERE ` + where
			list = `SELECT 'album', al.id, al.name,
				coalesce((SELECT group_concat(ar.name, ', ' ORDER BY x.position) FROM album_artists x JOIN artists ar ON ar.id = x.artist_id WHERE x.album_id = al.id), '')
				|| coalesce(' (' || substr(al.release_date, 1, 4) || ')', '') || CASE WHEN sa.album_id IS NULL THEN '' ELSE ', saved' END,
				ltrim(coalesce(substr(al.release_date, 1, 4), '') || CASE WHEN sa.album_id IS NULL THEN '' ELSE ', saved' END, ', '),
				` + creditsJSON("album_artists", "album_id", "al.id") + `, NULL, NULL,
				sa.album_id IS NOT NULL AS score` + from + ` ORDER BY score DESC, al.name LIMIT ?`
		case "playlist":
			where, args = matchAll(words, `fold(p.name) LIKE ?`, `fold(coalesce(p.description, '')) LIKE ?`)
			from = ` FROM playlists p WHERE p.removed_at IS NULL AND ` + where
			list = `SELECT 'playlist', id, name, d, d, '[]', NULL, NULL, score FROM (SELECT p.id, p.name,
				(SELECT count(*) FROM playlist_current c WHERE c.playlist_id = p.id) || ' items' || CASE WHEN p.managed = 1 THEN ', managed' ELSE '' END AS d,
				p.managed AS score` + from + `) ORDER BY score DESC, name LIMIT ?`
		default:
			continue
		}
		var n int
		if err := q.QueryRowContext(ctx, `SELECT count(*)`+from, args...).Scan(&n); err != nil {
			return List[FindResult]{}, err
		}
		total += n
		if n == 0 {
			continue
		}
		lim := limit
		if lim <= 0 {
			lim = -1
		}
		rows, err := q.QueryContext(ctx, list, append(args, lim)...)
		if err != nil {
			return List[FindResult]{}, err
		}
		for rows.Next() {
			var r FindResult
			var credits string
			var albumID, albumName sql.NullString
			if err := rows.Scan(&r.Type, &r.ID, &r.Name, &r.Detail, &r.Extra, &credits, &albumID, &albumName, &r.Score); err != nil {
				rows.Close()
				return List[FindResult]{}, err
			}
			if err := json.Unmarshal([]byte(credits), &r.Artists); err != nil {
				rows.Close()
				return List[FindResult]{}, fmt.Errorf("find: artists of %s %s: %w", r.Type, r.ID, err)
			}
			if len(r.Artists) == 0 {
				r.Artists = nil
			}
			if albumID.Valid {
				r.Album = &Ref{ID: albumID.String, Name: albumName.String}
			}
			r.URI = "spotify:" + r.Type + ":" + r.ID
			per[typ] = append(per[typ], r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return List[FindResult]{}, err
		}
	}
	return NewList(shareRows(per, types, limit), total, hint), nil
}

// shareRows picks up to limit rows round-robin across types (each list is
// already ranked), then returns them grouped in type order.
func shareRows(per map[string][]FindResult, types []string, limit int) []FindResult {
	take := map[string]int{}
	for n := 0; limit <= 0 || n < limit; {
		progressed := false
		for _, t := range types {
			if take[t] < len(per[t]) && (limit <= 0 || n < limit) {
				take[t]++
				n++
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
	var out []FindResult
	for _, t := range types {
		out = append(out, per[t][:take[t]]...)
	}
	return out
}

// WeightedName is an artist (Track empty) or track used as a discovery seed.
type WeightedName struct {
	Artist string
	Track  string
	Weight float64
}

// DefaultSeeds picks discovery seeds from listening data: the latest top
// artists (or tracks) of the short and medium ranges weighted by rank, or,
// without top data, the most-liked artists (highest affinity tracks).
func DefaultSeeds(ctx context.Context, q Querier, tracks bool, n int) ([]WeightedName, error) {
	kind, name := "artist", `(SELECT name FROM artists WHERE id = t.item_id)`
	main := `''`
	if tracks {
		kind, name = "track", `(SELECT name FROM tracks WHERE id = t.item_id)`
		main = `(SELECT a.name FROM track_artists ta JOIN artists a ON a.id = ta.artist_id WHERE ta.track_id = t.item_id AND ta.position = 0)`
	}
	query := `SELECT ` + name + `, ` + main + `, max((51 - t.rank) / 50.0 * CASE t.range WHEN 'short_term' THEN 1.0 ELSE 0.8 END) AS w
		FROM top_current t WHERE t.kind = ? AND t.range IN ('short_term', 'medium_term')
		GROUP BY t.item_id ORDER BY w DESC LIMIT ?`
	rows, err := q.QueryContext(ctx, query, kind, n)
	if err != nil {
		return nil, err
	}
	out, err := scanWeighted(rows, tracks)
	if err != nil || len(out) > 0 {
		return out, err
	}
	if tracks {
		rows, err = q.QueryContext(ctx, `SELECT t.name, a.name, af.score FROM track_affinity af
			JOIN tracks t ON t.id = af.track_id
			JOIN track_artists ta ON ta.track_id = t.id AND ta.position = 0 JOIN artists a ON a.id = ta.artist_id
			WHERE af.score > 0 ORDER BY af.score DESC, t.id LIMIT ?`, n)
	} else {
		rows, err = q.QueryContext(ctx, `SELECT a.name, '', count(*) AS c FROM saved_tracks s
			JOIN track_artists ta ON ta.track_id = s.track_id JOIN artists a ON a.id = ta.artist_id
			GROUP BY a.id ORDER BY c DESC, a.name LIMIT ?`, n)
	}
	if err != nil {
		return nil, err
	}
	out, err = scanWeighted(rows, tracks)
	if len(out) > 0 {
		top := out[0].Weight
		for i := range out {
			out[i].Weight = out[i].Weight / top
		}
	}
	return out, err
}

func scanWeighted(rows *sql.Rows, tracks bool) ([]WeightedName, error) {
	defer rows.Close()
	var out []WeightedName
	for rows.Next() {
		var first, second sql.NullString
		var w float64
		if err := rows.Scan(&first, &second, &w); err != nil {
			return nil, err
		}
		if !first.Valid || first.String == "" {
			continue
		}
		if tracks {
			out = append(out, WeightedName{Artist: second.String, Track: CleanTitle(first.String), Weight: w})
		} else {
			out = append(out, WeightedName{Artist: first.String, Weight: w})
		}
	}
	return out, rows.Err()
}

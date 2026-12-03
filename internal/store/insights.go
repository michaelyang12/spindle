package store

import (
	"context"
	"database/sql"
	"strings"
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
	// total counts the same rows the list reads, so an item whose artist or
	// track row is missing is left out of both.
	from := ` FROM top_items t ` + join + ` WHERE t.kind = ?1 AND t.range = ?2 AND t.captured_at = ?4`
	var total int
	if err := q.QueryRowContext(ctx, `SELECT count(*)`+from, kind, rng, prev.String, latest.String).Scan(&total); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT t.rank, t.item_id, `+name+`, `+detail+`,
			(SELECT p.rank FROM top_items p WHERE p.kind = t.kind AND p.range = t.range AND p.captured_at = ?3 AND p.item_id = t.item_id)`+
		from+` ORDER BY t.rank LIMIT ?5`,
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
	// Sources are where the tag came from: "yours" (genre tags you put on
	// the artist), "spotify" (Spotify genres) or both.
	Sources []string `json:"sources"`
}

// artistTagsSQL gives up to three genres of artist alias a: the genre tags
// recorded on the artist if any, else Spotify genres.
const artistTagsSQL = `coalesce((SELECT group_concat(tag, ', ') FROM (SELECT tag FROM current_tags c
		WHERE c.subject_type = 'artist' AND c.subject_id = a.id AND c.kind = 'genre' ORDER BY c.tag LIMIT 3)),
	(SELECT group_concat(value, ', ') FROM (SELECT value FROM json_each(a.genres) LIMIT 3)), '')`

// TopTags scores genres over the latest top artists for a range: each artist
// contributes (51 - rank) / 50 for each of its genre tags and Spotify
// genres (once when both name the same genre).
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
			SELECT ta.artist_id, ta.rank, ta.w, c.tag, 'yours'
			FROM ta JOIN current_tags c ON c.subject_type = 'artist' AND c.subject_id = ta.artist_id AND c.kind = 'genre'),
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
			trim(CASE WHEN max(instr(src, 'yours')) > 0 THEN 'yours' ELSE '' END ||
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

// FindTypes are the subject types find searches, in display order.
var FindTypes = []string{"track", "artist", "album", "playlist"}

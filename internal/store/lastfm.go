package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
)

// Last.fm methods, as recorded in lastfm_fetches.method.
const (
	MethodArtistTags    = "artist.getTopTags"
	MethodTrackTags     = "track.getTopTags"
	MethodArtistSimilar = "artist.getSimilar"
	MethodTrackSimilar  = "track.getSimilar"
)

type TagCount struct {
	Name  string `json:"tag"`
	Count int    `json:"count"`
}

type SimilarItem struct {
	Artist string  `json:"artist"`
	Track  string  `json:"track,omitempty"`
	Match  float64 `json:"match"`
}

// MaxTagsKept and MinTagCount bound what is stored per artist or track:
// Last.fm returns up to 100 tags, most of them noise.
const (
	MaxTagsKept = 15
	MinTagCount = 5
)

// personalTags are listening-habit tags that say nothing about the music.
var personalTags = map[string]bool{
	"seen live": true, "favorites": true, "favourites": true, "favorite": true, "favourite": true,
	"albums i own": true, "my favorite": true, "favorite songs": true, "favourite songs": true,
	"spotify": true, "under 2000 listeners": true, "check out": true, "loved": true,
}

// CleanTags lower-cases tags, merges duplicates, and drops personal, weak
// and excess ones, keeping Last.fm's order.
func CleanTags(tags []TagCount) []TagCount {
	var out []TagCount
	seen := map[string]bool{}
	for _, t := range tags {
		name := strings.Join(strings.Fields(strings.ToLower(t.Name)), " ")
		if name == "" || seen[name] || personalTags[name] || t.Count < MinTagCount {
			continue
		}
		seen[name] = true
		out = append(out, TagCount{Name: name, Count: t.Count})
		if len(out) == MaxTagsKept {
			break
		}
	}
	return out
}

// LastfmFetch is the bookkeeping row for one Last.fm lookup.
type LastfmFetch struct {
	FetchedAt time.Time
	Status    string
	Name      string
}

// GetFetch returns when a lookup last ran, or ok=false if it never did.
func GetFetch(ctx context.Context, q Querier, method, key string) (LastfmFetch, bool, error) {
	var f LastfmFetch
	var at string
	var name sql.NullString
	err := q.QueryRowContext(ctx, `SELECT fetched_at, status, name FROM lastfm_fetches WHERE method = ? AND key = ?`, method, key).
		Scan(&at, &f.Status, &name)
	if err == sql.ErrNoRows {
		return f, false, nil
	}
	if err != nil {
		return f, false, err
	}
	f.FetchedAt, _ = time.Parse(time.RFC3339, at)
	f.Name = name.String
	return f, true, nil
}

func RecordFetch(ctx context.Context, q execer, method, key, status, name string) error {
	_, err := q.ExecContext(ctx, `INSERT INTO lastfm_fetches (method, key, fetched_at, status, name) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (method, key) DO UPDATE SET fetched_at = excluded.fetched_at, status = excluded.status, name = excluded.name`,
		method, key, Now(), status, nullString(name))
	return err
}

// SaveArtistTags replaces the stored tags for a folded artist name.
func SaveArtistTags(ctx context.Context, q execer, artistKey string, tags []TagCount) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM artist_tags WHERE artist_key = ?`, artistKey); err != nil {
		return err
	}
	for i, t := range CleanTags(tags) {
		if _, err := q.ExecContext(ctx, `INSERT INTO artist_tags (artist_key, tag, count, rank) VALUES (?, ?, ?, ?)`,
			artistKey, t.Name, t.Count, i+1); err != nil {
			return err
		}
	}
	return nil
}

func SaveTrackTags(ctx context.Context, q execer, trackID string, tags []TagCount) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM track_tags WHERE track_id = ?`, trackID); err != nil {
		return err
	}
	for i, t := range CleanTags(tags) {
		if _, err := q.ExecContext(ctx, `INSERT INTO track_tags (track_id, tag, count, rank) VALUES (?, ?, ?, ?)`,
			trackID, t.Name, t.Count, i+1); err != nil {
			return err
		}
	}
	return nil
}

// ArtistTags returns the stored tags for folded artist names.
func ArtistTags(ctx context.Context, q Querier, keys []string) (map[string][]TagCount, error) {
	out := map[string][]TagCount{}
	for _, k := range keys {
		rows, err := q.QueryContext(ctx, `SELECT tag, count FROM artist_tags WHERE artist_key = ? ORDER BY rank`, k)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var t TagCount
			if err := rows.Scan(&t.Name, &t.Count); err != nil {
				rows.Close()
				return nil, err
			}
			out[k] = append(out[k], t)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type TagTarget struct {
	Key    string // folded artist name, or track ID
	Artist string
	Track  string // empty for artists
}

// ArtistsNeedingTags lists artist names with no tag lookup since before
// staleBefore (never-fetched first, then most credited in the library).
func ArtistsNeedingTags(ctx context.Context, q Querier, staleBefore time.Time, limit int) ([]TagTarget, error) {
	rows, err := q.QueryContext(ctx, `SELECT a.name_key, min(a.name) FROM artists a
		LEFT JOIN lastfm_fetches f ON f.method = ? AND f.key = a.name_key
		LEFT JOIN track_artists ta ON ta.artist_id = a.id
		WHERE a.name_key IS NOT NULL AND a.name_key <> '' AND (f.key IS NULL OR f.fetched_at < ?)
		GROUP BY a.name_key
		ORDER BY max(f.key IS NOT NULL), count(ta.track_id) DESC, a.name_key
		LIMIT ?`, MethodArtistTags, staleBefore.UTC().Format(time.RFC3339), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TagTarget
	for rows.Next() {
		var t TagTarget
		if err := rows.Scan(&t.Key, &t.Artist); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TracksNeedingTags lists tracks with no tag lookup since before
// staleBefore, highest affinity first.
func TracksNeedingTags(ctx context.Context, q Querier, staleBefore time.Time, limit int) ([]TagTarget, error) {
	rows, err := q.QueryContext(ctx, `SELECT t.id, t.name, ar.name FROM tracks t
		JOIN track_artists ta ON ta.track_id = t.id AND ta.position = 0
		JOIN artists ar ON ar.id = ta.artist_id
		JOIN track_affinity af ON af.track_id = t.id
		LEFT JOIN lastfm_fetches f ON f.method = ? AND f.key = t.id
		WHERE f.key IS NULL OR f.fetched_at < ?
		ORDER BY f.key IS NOT NULL, af.score DESC, t.id
		LIMIT ?`, MethodTrackTags, staleBefore.UTC().Format(time.RFC3339), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TagTarget
	for rows.Next() {
		var t TagTarget
		if err := rows.Scan(&t.Key, &t.Track, &t.Artist); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountUntagged counts artist names and tracks never looked up on Last.fm.
func CountUntagged(ctx context.Context, q Querier) (artists, tracks int, err error) {
	err = q.QueryRowContext(ctx, `SELECT
		(SELECT count(DISTINCT name_key) FROM artists a WHERE name_key <> '' AND NOT EXISTS
			(SELECT 1 FROM lastfm_fetches f WHERE f.method = ?1 AND f.key = a.name_key)),
		(SELECT count(*) FROM tracks t WHERE NOT EXISTS
			(SELECT 1 FROM lastfm_fetches f WHERE f.method = ?2 AND f.key = t.id))`,
		MethodArtistTags, MethodTrackTags).Scan(&artists, &tracks)
	return
}

// SimilarKey identifies a similarity seed: the folded artist name, plus the
// folded title for tracks.
func SimilarKey(artist, track string) string {
	if track == "" {
		return Fold(artist)
	}
	return Fold(artist) + "\t" + Fold(track)
}

func SaveSimilar(ctx context.Context, q execer, kind, seedKey string, items []SimilarItem) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM similar_cache WHERE kind = ? AND seed_key = ?`, kind, seedKey); err != nil {
		return err
	}
	for i, it := range items {
		if _, err := q.ExecContext(ctx, `INSERT INTO similar_cache (kind, seed_key, rank, artist, track, match) VALUES (?, ?, ?, ?, ?, ?)`,
			kind, seedKey, i+1, it.Artist, nullString(it.Track), it.Match); err != nil {
			return err
		}
	}
	return nil
}

func CachedSimilar(ctx context.Context, q Querier, kind, seedKey string) ([]SimilarItem, error) {
	rows, err := q.QueryContext(ctx, `SELECT artist, coalesce(track, ''), match FROM similar_cache WHERE kind = ? AND seed_key = ? ORDER BY rank`, kind, seedKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SimilarItem{}
	for rows.Next() {
		var it SimilarItem
		if err := rows.Scan(&it.Artist, &it.Track, &it.Match); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// LocalArtist is a library artist matched by folded name.
type LocalArtist struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	SavedTracks int    `json:"saved_tracks"`
	Followed    bool   `json:"followed"`
}

// LocalArtistsByKey finds library artists by folded name. When several
// Spotify artists share a name, the one with most liked songs wins.
func LocalArtistsByKey(ctx context.Context, q Querier, keys []string) (map[string]LocalArtist, error) {
	out := map[string]LocalArtist{}
	for _, k := range slices.Compact(slices.Sorted(slices.Values(keys))) {
		var a LocalArtist
		err := q.QueryRowContext(ctx, `SELECT a.id, a.name,
				(SELECT count(*) FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id WHERE ta.artist_id = a.id) AS n,
				EXISTS (SELECT 1 FROM followed_artists f WHERE f.artist_id = a.id)
			FROM artists a WHERE a.name_key = ? ORDER BY n DESC, a.id LIMIT 1`, k).Scan(&a.ID, &a.Name, &a.SavedTracks, &a.Followed)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[k] = a
	}
	return out, nil
}

// LocalTrackByName finds a library track by folded artist and title.
func LocalTrackByName(ctx context.Context, q Querier, artist, title string) (string, bool, error) {
	var id string
	err := q.QueryRowContext(ctx, `SELECT t.id FROM tracks t
		JOIN track_artists ta ON ta.track_id = t.id JOIN artists a ON a.id = ta.artist_id
		WHERE t.name_key = ? AND a.name_key = ?
		ORDER BY EXISTS (SELECT 1 FROM saved_tracks s WHERE s.track_id = t.id) DESC, t.id LIMIT 1`, Fold(title), Fold(artist)).Scan(&id)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return id, err == nil, err
}

// MainArtist returns the first credited artist of a track.
func MainArtist(ctx context.Context, q Querier, trackID string) (artist, title string, err error) {
	err = q.QueryRowContext(ctx, `SELECT a.name, t.name FROM tracks t
		JOIN track_artists ta ON ta.track_id = t.id AND ta.position = 0 JOIN artists a ON a.id = ta.artist_id
		WHERE t.id = ?`, trackID).Scan(&artist, &title)
	return
}

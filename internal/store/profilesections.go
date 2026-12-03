package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
)

// The profile's sections, each read in its declared order. name_key in an
// order is the entity's match key (match_key), compared by bytes.

// idCount is an entity ID with a count.
type idCount struct {
	id string
	n  int
}

func scanIDCount(r *sql.Rows) (idCount, error) {
	var x idCount
	return x, r.Scan(&x.id, &x.n)
}

func profileTopArtists(ctx context.Context, q Querier, rng string, pg Paging) (contract.List[TopArtist], error) {
	const from = ` FROM top_current t JOIN artists a ON a.id = t.item_id WHERE t.kind = 'artist' AND t.range = ?`
	rows, total, err := pageQuery(ctx, q, `SELECT count(*)`+from, []any{rng},
		`SELECT a.id, t.rank`+from+` ORDER BY t.rank`, []any{rng}, pg, scanIDCount)
	if err != nil {
		return contract.List[TopArtist]{}, err
	}
	items, err := mapEach(rows, func(r idCount) (TopArtist, error) {
		a, err := ArtistEntity(ctx, q, r.id)
		if err != nil {
			return TopArtist{}, err
		}
		g, err := artistGenres(ctx, q, r.id)
		return TopArtist{Rank: r.n, Artist: a.ArtistRef, ArtistGenres: g}, err
	})
	return contract.NewList(items, total, pg.Limit, pg.Offset, TopOrder), err
}

func profileTopTracks(ctx context.Context, q Querier, rng string, pg Paging) (contract.List[TopTrack], error) {
	const from = ` FROM top_current t JOIN tracks tr ON tr.id = t.item_id WHERE t.kind = 'track' AND t.range = ?`
	rows, total, err := pageQuery(ctx, q, `SELECT count(*)`+from, []any{rng},
		`SELECT tr.id, t.rank`+from+` ORDER BY t.rank`, []any{rng}, pg, scanIDCount)
	if err != nil {
		return contract.List[TopTrack]{}, err
	}
	items, err := mapEach(rows, func(r idCount) (TopTrack, error) {
		t, err := trackRef(ctx, q, r.id)
		return TopTrack{Rank: r.n, Track: t}, err
	})
	return contract.NewList(items, total, pg.Limit, pg.Offset, TopOrder), err
}

func mostLikedArtists(ctx context.Context, q Querier, pg Paging) (contract.List[LikedArtist], error) {
	const from = ` FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id JOIN artists a ON a.id = ta.artist_id`
	rows, total, err := pageQuery(ctx, q, `SELECT count(DISTINCT a.id)`+from, nil,
		`SELECT a.id, count(DISTINCT s.track_id) AS n`+from+` GROUP BY a.id ORDER BY n DESC, coalesce(a.match_key, ''), a.id`,
		nil, pg, scanIDCount)
	if err != nil {
		return contract.List[LikedArtist]{}, err
	}
	items, err := mapEach(rows, func(r idCount) (LikedArtist, error) {
		a, err := ArtistEntity(ctx, q, r.id)
		if err != nil {
			return LikedArtist{}, err
		}
		g, err := artistGenres(ctx, q, r.id)
		return LikedArtist{Artist: a.ArtistRef, SavedTrackCount: r.n, ArtistGenres: g}, err
	})
	return contract.NewList(items, total, pg.Limit, pg.Offset, OrderMostLiked), err
}

func tagUses(ctx context.Context, q Querier, pg Paging) (contract.List[TagUse], error) {
	items, total, err := pageQuery(ctx, q, `SELECT count(DISTINCT tag) FROM current_tags`, nil,
		`SELECT tag, min(kind), count(*) AS n, count(*) FILTER (WHERE subject_type = 'track'),
			count(*) FILTER (WHERE subject_type = 'artist'), count(*) FILTER (WHERE subject_type = 'album'),
			count(*) FILTER (WHERE subject_type = 'playlist')
		FROM current_tags GROUP BY tag ORDER BY n DESC, tag`, nil, pg, func(r *sql.Rows) (TagUse, error) {
			var u TagUse
			c := &u.SubjectCountByType
			return u, r.Scan(&u.Tag, &u.Kind, &u.SubjectCount, &c.Track, &c.Artist, &c.Album, &c.Playlist)
		})
	return contract.NewList(items, total, pg.Limit, pg.Offset, OrderTagUse), err
}

func subjectNotes(ctx context.Context, q Querier, pg Paging) (contract.List[SubjectNote], error) {
	type noteRow struct {
		note    SubjectNote
		typ, id string
	}
	rows, total, err := pageQuery(ctx, q, `SELECT count(*) FROM judgments WHERE op = 'note'`, nil,
		`SELECT id, subject_type, subject_id, note, created_at FROM judgments WHERE op = 'note' ORDER BY id DESC`,
		nil, pg, func(r *sql.Rows) (noteRow, error) {
			var x noteRow
			return x, r.Scan(&x.note.JudgmentID, &x.typ, &x.id, &x.note.Text, &x.note.CreatedAt)
		})
	if err != nil {
		return contract.List[SubjectNote]{}, err
	}
	items, err := mapEach(rows, func(r noteRow) (SubjectNote, error) {
		n := r.note
		n.CreatedAt = contract.StoredTime(n.CreatedAt)
		var err error
		n.Subject, err = SubjectRefOr(ctx, q, r.typ, r.id)
		return n, err
	})
	return contract.NewList(items, total, pg.Limit, pg.Offset, OrderNotes), err
}

func tagCoverage(ctx context.Context, q Querier) (TagCoverage, error) {
	var c TagCoverage
	k, t := &c.TaggedLikedSongCountByKind, &c.TaggedSubjectCountByType
	err := q.QueryRowContext(ctx, `WITH ct AS MATERIALIZED (SELECT subject_type, subject_id, kind FROM current_tags),
			liked AS (SELECT s.track_id, (SELECT group_concat(DISTINCT ct.kind) FROM ct
				WHERE ct.subject_type = 'track' AND ct.subject_id = s.track_id) AS kinds FROM saved_tracks s),
			subjects AS (SELECT DISTINCT subject_type, subject_id FROM ct)
		SELECT count(*), count(kinds), count(CASE WHEN instr(kinds, 'mood') THEN 1 END),
			count(CASE WHEN instr(kinds, 'energy') THEN 1 END), count(CASE WHEN instr(kinds, 'context') THEN 1 END),
			count(CASE WHEN instr(kinds, 'genre') THEN 1 END),
			(SELECT count(*) FROM subjects),
			(SELECT count(*) FROM subjects WHERE subject_type = 'track'), (SELECT count(*) FROM subjects WHERE subject_type = 'artist'),
			(SELECT count(*) FROM subjects WHERE subject_type = 'album'), (SELECT count(*) FROM subjects WHERE subject_type = 'playlist')
		FROM liked`).Scan(&c.LikedSongCount, &c.TaggedLikedSongCount, &k.Mood, &k.Energy, &k.Context, &k.Genre,
		&c.TaggedSubjectCount, &t.Track, &t.Artist, &t.Album, &t.Playlist)
	return c, err
}

// likedGenresSQL defines lg: one row per liked song and genre, from genre
// tags on the song or any of its artists and from its artists' Spotify
// genres (lower case).
const likedGenresSQL = `WITH lg AS (
	SELECT s.track_id, lower(g.value) AS genre FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id
		JOIN artists a ON a.id = ta.artist_id, json_each(a.genres) g WHERE g.type = 'text' AND g.value <> ''
	UNION SELECT s.track_id, c.tag FROM saved_tracks s JOIN track_artists ta ON ta.track_id = s.track_id
		JOIN current_tags c ON c.subject_type = 'artist' AND c.subject_id = ta.artist_id AND c.kind = 'genre'
	UNION SELECT s.track_id, c.tag FROM saved_tracks s
		JOIN current_tags c ON c.subject_type = 'track' AND c.subject_id = s.track_id AND c.kind = 'genre')`

func genreCounts(ctx context.Context, q Querier, pg Paging) (contract.List[GenreCount], error) {
	items, total, err := pageQuery(ctx, q, likedGenresSQL+` SELECT count(DISTINCT genre) FROM lg`, nil,
		likedGenresSQL+` SELECT genre, count(*) AS n FROM lg GROUP BY genre ORDER BY n DESC, genre`, nil, pg,
		func(r *sql.Rows) (GenreCount, error) {
			var g GenreCount
			return g, r.Scan(&g.Genre, &g.LikedSongCount)
		})
	return contract.NewList(items, total, pg.Limit, pg.Offset, OrderGenreCount), err
}

func decadeCounts(ctx context.Context, q Querier) (contract.List[DecadeCount], error) {
	items, err := scanAll(ctx, q, `SELECT CAST(substr(al.release_date, 1, 3) AS INTEGER) * 10 AS decade, count(*)
		FROM saved_tracks s JOIN tracks t ON t.id = s.track_id JOIN albums al ON al.id = t.album_id
		WHERE al.release_date GLOB '[0-9][0-9][0-9][0-9]*' GROUP BY decade ORDER BY decade`, nil,
		func(r *sql.Rows) (DecadeCount, error) {
			var d DecadeCount
			return d, r.Scan(&d.Decade, &d.LikedSongCount)
		})
	return contract.Complete(items, OrderDecades), err
}

// recentSaves lists liked songs newest first. A song stored without a
// saved time has no place in that order, so it is left out.
func recentSaves(ctx context.Context, q Querier, pg Paging) (contract.List[SavedTrack], error) {
	type savedRow struct{ id, at string }
	const from = ` FROM saved_tracks s JOIN tracks t ON t.id = s.track_id WHERE coalesce(s.added_at, '') <> ''`
	rows, total, err := pageQuery(ctx, q, `SELECT count(*)`+from, nil,
		`SELECT t.id, s.added_at`+from+` ORDER BY s.added_at DESC, t.id`, nil, pg, func(r *sql.Rows) (savedRow, error) {
			var x savedRow
			return x, r.Scan(&x.id, &x.at)
		})
	if err != nil {
		return contract.List[SavedTrack]{}, err
	}
	items, err := mapEach(rows, func(r savedRow) (SavedTrack, error) {
		t, err := trackRef(ctx, q, r.id)
		return SavedTrack{Track: t, SavedAt: contract.StoredTime(r.at)}, err
	})
	return contract.NewList(items, total, pg.Limit, pg.Offset, OrderRecentSaves), err
}

func onRepeat(ctx context.Context, q Querier, asOf time.Time, pg Paging) (contract.List[PlayedTrack], error) {
	from, to := window(asOf, OnRepeatDays)
	const where = ` FROM plays p JOIN tracks t ON t.id = p.track_id WHERE p.played_at > ? AND p.played_at <= ?`
	rows, total, err := pageQuery(ctx, q, `SELECT count(DISTINCT t.id)`+where, []any{from, to},
		`SELECT t.id, count(*) AS n`+where+` GROUP BY t.id ORDER BY n DESC, coalesce(t.match_key, ''), t.id`,
		[]any{from, to}, pg, scanIDCount)
	if err != nil {
		return contract.List[PlayedTrack]{}, err
	}
	items, err := mapEach(rows, func(r idCount) (PlayedTrack, error) {
		t, err := trackRef(ctx, q, r.id)
		return PlayedTrack{Track: t, PlayCount: r.n}, err
	})
	return contract.NewList(items, total, pg.Limit, pg.Offset, OrderOnRepeat), err
}

// topAffinity lists tracks whose affinity, rounded as reported, is above
// 0, ordered by that rounded score.
func topAffinity(ctx context.Context, q Querier, pg Paging) (contract.List[AffinityTrack], error) {
	const from = ` FROM track_affinity a CROSS JOIN affinity_weights w JOIN tracks t ON t.id = a.track_id
		WHERE round(a.score, 3) > 0`
	rows, total, err := pageQuery(ctx, q, `SELECT count(*)`+from, nil,
		`SELECT t.id, `+affinitySQL+from+` ORDER BY round(a.score, 3) DESC, coalesce(t.match_key, ''), t.id`,
		nil, pg, scanAffinityRow)
	if err != nil {
		return contract.List[AffinityTrack]{}, err
	}
	items, err := mapEach(rows, func(r affinityRow) (AffinityTrack, error) {
		t, err := trackRef(ctx, q, r.trackID)
		return AffinityTrack{Track: t, Affinity: r.affinity}, err
	})
	return contract.NewList(items, total, pg.Limit, pg.Offset, OrderTopAffinity), err
}

func playlistsBySize(ctx context.Context, q Querier, pg Paging) (contract.List[contract.PlaylistRef], error) {
	const from = ` FROM playlists WHERE removed_at IS NULL`
	ids, total, err := pageQuery(ctx, q, `SELECT count(*)`+from, nil,
		`SELECT id`+from+` ORDER BY total DESC, coalesce(match_key, ''), id`, nil, pg, func(r *sql.Rows) (string, error) {
			var id string
			return id, r.Scan(&id)
		})
	if err != nil {
		return contract.List[contract.PlaylistRef]{}, err
	}
	items, err := mapEach(ids, func(id string) (contract.PlaylistRef, error) { return PlaylistRefOf(ctx, q, id) })
	return contract.NewList(items, total, pg.Limit, pg.Offset, OrderPlaylistsSize), err
}

package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"

	"github.com/michaelyang12/spindle/internal/contract"
)

// ErrNeverCaptured is returned for a top range with no stored capture.
var ErrNeverCaptured = errors.New("top range never captured")

// Top capture states (urn:spindle:top.*:2 data.state).
const (
	TopStateOK           = "ok"
	TopStateEmptyCapture = "empty_capture"
	TopStateNoGenres     = "no_genres"
)

// Movements compare a rank with the previous capture.
const (
	MoveNew     = "new"
	MoveUp      = "up"
	MoveDown    = "down"
	MoveSame    = "same"
	MoveUnknown = "unknown"
)

// TopOrder is the order of every top list: rank is unique in a capture.
var TopOrder = []string{"rank"}

// TopTagOrder is the order of top tags.
var TopTagOrder = []string{"-weight", "tag"}

// TopArtistEntry is one artist of a top capture.
type TopArtistEntry struct {
	Rank   int                `json:"rank"`
	Artist contract.ArtistRef `json:"artist"`
	ArtistGenres
	PreviousRank *int   `json:"previous_rank"`
	Movement     string `json:"movement"`
}

// TopTrackEntry is one track of a top capture.
type TopTrackEntry struct {
	Rank         int               `json:"rank"`
	Track        contract.TrackRef `json:"track"`
	PreviousRank *int              `json:"previous_rank"`
	Movement     string            `json:"movement"`
}

// TopArtists is the data of urn:spindle:top.artists:2.
type TopArtists struct {
	TopCapture
	Artists contract.List[TopArtistEntry] `json:"artists"`
}

// TopTracks is the data of urn:spindle:top.tracks:2.
type TopTracks struct {
	TopCapture
	Tracks contract.List[TopTrackEntry] `json:"tracks"`
}

// TopCapture describes the capture a top list shows and the one it is
// compared with.
type TopCapture struct {
	Range              string  `json:"range"`
	CapturedAt         string  `json:"captured_at"`
	PreviousCapturedAt *string `json:"previous_captured_at"`
	State              string  `json:"state"`
}

// captureInfo is the latest capture of a kind and range and the one
// before it.
type captureInfo struct {
	latest, prev string
	hasPrev      bool
	size         int
}

func latestCaptures(ctx context.Context, q Querier, kind, rng string) (captureInfo, error) {
	type row struct {
		at   string
		size int
	}
	rows, err := scanAll(ctx, q, `SELECT captured_at, size FROM top_captures WHERE kind = ? AND range = ?
		ORDER BY captured_at DESC LIMIT 2`, []any{kind, rng}, func(r *sql.Rows) (row, error) {
		var x row
		return x, r.Scan(&x.at, &x.size)
	})
	if err != nil {
		return captureInfo{}, err
	}
	if len(rows) == 0 {
		return captureInfo{}, ErrNeverCaptured
	}
	c := captureInfo{latest: rows[0].at, size: rows[0].size}
	if len(rows) == 2 {
		c.prev, c.hasPrev = rows[1].at, true
	}
	return c, nil
}

func (c captureInfo) describe(rng string) TopCapture {
	out := TopCapture{Range: rng, CapturedAt: contract.StoredTime(c.latest), State: TopStateOK}
	if c.hasPrev {
		out.PreviousCapturedAt = contract.StoredTimeOrNull(c.prev)
	}
	if c.size == 0 {
		out.State = TopStateEmptyCapture
	}
	return out
}

// movement compares rank with the previous capture's rank.
func movement(rank int, prev *int, hasPrev bool) string {
	switch {
	case !hasPrev:
		return MoveUnknown
	case prev == nil:
		return MoveNew
	case *prev > rank:
		return MoveUp
	case *prev < rank:
		return MoveDown
	}
	return MoveSame
}

// topRow is a ranked item of the latest capture with its previous rank.
type topRow struct {
	rank int
	id   string
	prev *int
}

// topRows pages the latest capture of kind; items whose artist or track
// row is missing are left out of total as well as the page.
func topRows(ctx context.Context, q Querier, kind, rng string, c captureInfo, pg Paging) ([]topRow, int, error) {
	table := map[string]string{"artist": "artists", "track": "tracks"}[kind]
	from := ` FROM top_items t JOIN ` + table + ` x ON x.id = t.item_id WHERE t.kind = ? AND t.range = ? AND t.captured_at = ?`
	return pageQuery(ctx, q, `SELECT count(*)`+from, []any{kind, rng, c.latest},
		`SELECT t.rank, t.item_id, (SELECT p.rank FROM top_items p WHERE p.kind = t.kind AND p.range = t.range
			AND p.captured_at = ? AND p.item_id = t.item_id)`+from+` ORDER BY t.rank`,
		[]any{c.prev, kind, rng, c.latest}, pg, func(r *sql.Rows) (topRow, error) {
			var x topRow
			var prev sql.NullInt64
			err := r.Scan(&x.rank, &x.id, &prev)
			if prev.Valid {
				p := int(prev.Int64)
				x.prev = &p
			}
			return x, err
		})
}

// GetTopArtists reads the latest capture of top artists for a range,
// compared with the capture before it; ErrNeverCaptured when there is
// none.
func GetTopArtists(ctx context.Context, q Querier, rng string, pg Paging) (*TopArtists, error) {
	c, err := latestCaptures(ctx, q, "artist", rng)
	if err != nil {
		return nil, err
	}
	rows, total, err := topRows(ctx, q, "artist", rng, c, pg)
	if err != nil {
		return nil, err
	}
	items, err := mapEach(rows, func(r topRow) (TopArtistEntry, error) {
		e := TopArtistEntry{Rank: r.rank, Movement: movement(r.rank, r.prev, c.hasPrev)}
		if c.hasPrev {
			e.PreviousRank = r.prev
		}
		a, err := ArtistEntity(ctx, q, r.id)
		if err != nil {
			return e, err
		}
		e.Artist = a.ArtistRef
		e.ArtistGenres, err = artistGenres(ctx, q, r.id)
		return e, err
	})
	if err != nil {
		return nil, err
	}
	return &TopArtists{TopCapture: c.describe(rng), Artists: contract.NewList(items, total, pg.Limit, pg.Offset, TopOrder)}, nil
}

// GetTopTracks reads the latest capture of top tracks for a range,
// compared with the capture before it; ErrNeverCaptured when there is
// none.
func GetTopTracks(ctx context.Context, q Querier, rng string, pg Paging) (*TopTracks, error) {
	c, err := latestCaptures(ctx, q, "track", rng)
	if err != nil {
		return nil, err
	}
	rows, total, err := topRows(ctx, q, "track", rng, c, pg)
	if err != nil {
		return nil, err
	}
	items, err := mapEach(rows, func(r topRow) (TopTrackEntry, error) {
		e := TopTrackEntry{Rank: r.rank, Movement: movement(r.rank, r.prev, c.hasPrev)}
		if c.hasPrev {
			e.PreviousRank = r.prev
		}
		var err error
		e.Track, err = trackRef(ctx, q, r.id)
		return e, err
	})
	if err != nil {
		return nil, err
	}
	return &TopTracks{TopCapture: c.describe(rng), Tracks: contract.NewList(items, total, pg.Limit, pg.Offset, TopOrder)}, nil
}

// TopTags is the data of urn:spindle:top.tags:2.
type TopTags struct {
	Range string `json:"range"`
	// CapturedAt is the top-artists capture the weights come from.
	CapturedAt     string                     `json:"captured_at"`
	TopArtistCount int                        `json:"top_artist_count"`
	State          string                     `json:"state"`
	Tags           contract.List[GenreWeight] `json:"tags"`
}

// GenreWeight is one genre of the top artists, weighted by their ranks.
type GenreWeight struct {
	Tag            string               `json:"tag"`
	Weight         float64              `json:"weight"`
	ArtistCount    int                  `json:"artist_count"`
	ExampleArtists []contract.ArtistRef `json:"example_artists"`
	// Sources are tag (the user's genre tags on the artists), spotify, or
	// both, in that order.
	Sources []string `json:"sources"`
}

// GetTopTags weights genres over the latest top artists for a range: an
// artist at rank r adds (51 - r) / 50 for each of its genre tags and
// Spotify genres, once when both name the same genre. ErrNeverCaptured
// when the range has no capture.
func GetTopTags(ctx context.Context, q Querier, rng string, pg Paging) (*TopTags, error) {
	c, err := latestCaptures(ctx, q, "artist", rng)
	if err != nil {
		return nil, err
	}
	type genreRow struct {
		rank       int
		id, name   string
		src, genre string
	}
	from := ` FROM top_items t JOIN artists a ON a.id = t.item_id`
	where := ` t.kind = 'artist' AND t.range = ? AND t.captured_at = ?`
	rows, err := scanAll(ctx, q, `SELECT t.rank, a.id, a.name, 'spotify', lower(j.value)`+from+`, json_each(a.genres) j
			WHERE`+where+` AND j.type = 'text' AND j.value <> ''
		UNION ALL
		SELECT t.rank, a.id, a.name, 'tag', c.tag`+from+`
			JOIN current_tags c ON c.subject_type = 'artist' AND c.subject_id = a.id AND c.kind = 'genre'
			WHERE`+where+`
		ORDER BY 1`, []any{rng, c.latest, rng, c.latest}, func(r *sql.Rows) (genreRow, error) {
		var x genreRow
		return x, r.Scan(&x.rank, &x.id, &x.name, &x.src, &x.genre)
	})
	if err != nil {
		return nil, err
	}
	type acc struct {
		weight       float64
		artists      map[string]bool
		examples     []contract.ArtistRef
		tag, spotify bool
	}
	byGenre := map[string]*acc{}
	for _, r := range rows {
		g := byGenre[r.genre]
		if g == nil {
			g = &acc{artists: map[string]bool{}}
			byGenre[r.genre] = g
		}
		g.tag = g.tag || r.src == GenreSourceTag
		g.spotify = g.spotify || r.src == GenreSourceSpotify
		if g.artists[r.id] {
			continue
		}
		g.artists[r.id] = true
		g.weight += float64(51-r.rank) / 50
		if len(g.examples) < 3 {
			g.examples = append(g.examples, contract.NewArtistRef(r.id, r.name))
		}
	}
	all := make([]GenreWeight, 0, len(byGenre))
	for genre, g := range byGenre {
		sources := []string{}
		if g.tag {
			sources = append(sources, GenreSourceTag)
		}
		if g.spotify {
			sources = append(sources, GenreSourceSpotify)
		}
		all = append(all, GenreWeight{Tag: genre, Weight: math.Round(g.weight*100) / 100, ArtistCount: len(g.artists),
			ExampleArtists: g.examples, Sources: sources})
	}
	slices.SortFunc(all, func(a, b GenreWeight) int {
		return cmp.Or(cmp.Compare(b.Weight, a.Weight), cmp.Compare(a.Tag, b.Tag))
	})
	out := &TopTags{Range: rng, CapturedAt: contract.StoredTime(c.latest), TopArtistCount: c.size, State: TopStateOK,
		Tags: contract.Page(all, pg.Limit, pg.Offset, TopTagOrder)}
	switch {
	case c.size == 0:
		out.State = TopStateEmptyCapture
	case len(all) == 0:
		out.State = TopStateNoGenres
	}
	return out, nil
}

// FindTypes are the subject types find searches, in display order.
var FindTypes = []string{"track", "artist", "album", "playlist"}

// Package discover finds music outside the library through Last.fm
// similarity, caching every lookup in the database.
package discover

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/michaelyang12/spindle/internal/lastfm"
	"github.com/michaelyang12/spindle/internal/store"
)

const (
	// SimilarTTL is how long cached similarity results are used.
	SimilarTTL = 30 * 24 * time.Hour
	// SimilarFetch is how many results are requested and cached per seed.
	SimilarFetch = 100
)

type Finder struct {
	DB     *store.DB
	LastFM *lastfm.Client
	// Refresh ignores cached results.
	Refresh bool
}

// Similar returns Last.fm's similar artists (track == "") or tracks for a
// seed, best first, from the cache when it is fresh. A seed Last.fm does not
// know yields an empty list.
func (f *Finder) Similar(ctx context.Context, artist, track string) ([]store.SimilarItem, error) {
	kind, method := "artist", store.MethodArtistSimilar
	if track != "" {
		kind, method = "track", store.MethodTrackSimilar
	}
	key := store.SimilarKey(artist, track)
	if !f.Refresh {
		fetch, ok, err := store.GetFetch(ctx, f.DB, method, key)
		if err != nil {
			return nil, err
		}
		if ok && time.Since(fetch.FetchedAt) < SimilarTTL {
			return store.CachedSimilar(ctx, f.DB, kind, key)
		}
	}
	if f.LastFM == nil {
		return nil, lastfm.ErrNoKey
	}
	var res []lastfm.Similar
	var err error
	if track == "" {
		res, err = f.LastFM.ArtistSimilar(ctx, artist, SimilarFetch)
	} else {
		res, err = f.LastFM.TrackSimilar(ctx, artist, track, SimilarFetch)
	}
	status := "ok"
	if lastfm.IsNotFound(err) {
		status, err = "not_found", nil
	}
	if err != nil {
		return nil, err
	}
	items := make([]store.SimilarItem, len(res))
	for i, r := range res {
		items[i] = store.SimilarItem{Artist: r.Artist, Track: r.Track, Match: r.Match}
	}
	err = f.DB.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.SaveSimilar(ctx, tx, kind, key, items); err != nil {
			return err
		}
		return store.RecordFetch(ctx, tx, method, key, status, "")
	})
	return items, err
}

// ArtistTags returns Last.fm tags for artist names, fetching (and storing)
// those never looked up. Failures leave a name without tags.
func (f *Finder) ArtistTags(ctx context.Context, names []string) (map[string][]store.TagCount, error) {
	keys := make([]string, len(names))
	for i, n := range names {
		keys[i] = store.Fold(n)
		if f.LastFM == nil {
			continue
		}
		if _, ok, err := store.GetFetch(ctx, f.DB, store.MethodArtistTags, keys[i]); err != nil || ok {
			if err != nil {
				return nil, err
			}
			continue
		}
		tags, name, err := f.LastFM.ArtistTopTags(ctx, n)
		status := "ok"
		switch {
		case lastfm.IsNotFound(err):
			status = "not_found"
		case errors.Is(err, lastfm.ErrBadKey), ctx.Err() != nil:
			return nil, err
		case err != nil:
			continue
		}
		tc := make([]store.TagCount, len(tags))
		for j, t := range tags {
			tc[j] = store.TagCount{Name: t.Name, Count: t.Count}
		}
		err = f.DB.Tx(ctx, func(tx *sql.Tx) error {
			if err := store.SaveArtistTags(ctx, tx, keys[i], tc); err != nil {
				return err
			}
			return store.RecordFetch(ctx, tx, store.MethodArtistTags, keys[i], status, name)
		})
		if err != nil {
			return nil, err
		}
	}
	return store.ArtistTags(ctx, f.DB, keys)
}

// Seed is an artist (Track == "") or track to find music similar to.
type Seed struct {
	Artist string  `json:"artist"`
	Track  string  `json:"track,omitempty"`
	Weight float64 `json:"weight"`
}

func (s Seed) Label() string {
	if s.Track == "" {
		return s.Artist
	}
	return s.Artist + " - " + s.Track
}

// Candidate is an artist (or track) outside the library, scored by how
// strongly the seeds point at it.
type Candidate struct {
	Artist  string           `json:"artist"`
	Track   string           `json:"track,omitempty"`
	Score   float64          `json:"score"`
	Seeds   int              `json:"seeds"`
	Because []string         `json:"because"`
	Tags    []store.TagCount `json:"tags"`
}

// Options controls Discover.
type Options struct {
	// Tracks returns similar tracks instead of artists.
	Tracks bool
	// KeepKnownArtists keeps tracks by artists already in the library (only
	// with Tracks; the tracks themselves are still new).
	KeepKnownArtists bool
}

type Result struct {
	Seeds      []Seed      `json:"seeds"`
	Candidates []Candidate `json:"candidates"`
	// SeedErrors lists seeds whose lookup failed.
	SeedErrors []string `json:"seed_errors,omitempty"`
}

// Discover gathers similar artists or tracks for every seed and keeps those
// not in the library, scoring each by the sum of seed weight x match. Seed
// lookups that fail are reported and skipped; key and rate-limit errors stop
// the search.
func (f *Finder) Discover(ctx context.Context, seeds []Seed, opt Options) (*Result, error) {
	res := &Result{Seeds: seeds}
	type acc struct {
		Candidate
		contrib map[string]float64
	}
	byKey := map[string]*acc{}
	var order []string
	for _, sd := range seeds {
		track := ""
		if opt.Tracks {
			track = sd.Track
		}
		items, err := f.Similar(ctx, sd.Artist, track)
		var rl *lastfm.RateLimitError
		switch {
		case errors.Is(err, lastfm.ErrBadKey), errors.Is(err, lastfm.ErrNoKey), errors.As(err, &rl), ctx.Err() != nil:
			return nil, err
		case err != nil:
			res.SeedErrors = append(res.SeedErrors, sd.Label()+": "+err.Error())
			continue
		}
		for _, it := range items {
			key := store.SimilarKey(it.Artist, it.Track)
			a, ok := byKey[key]
			if !ok {
				a = &acc{Candidate: Candidate{Artist: it.Artist, Track: it.Track}, contrib: map[string]float64{}}
				byKey[key] = a
				order = append(order, key)
			}
			w := sd.Weight * it.Match
			if w > a.contrib[sd.Label()] {
				a.Score += w - a.contrib[sd.Label()]
				a.contrib[sd.Label()] = w
			}
		}
	}
	var artistKeys []string
	for _, k := range order {
		artistKeys = append(artistKeys, store.Fold(byKey[k].Artist))
	}
	known, err := store.LocalArtistsByKey(ctx, f.DB, artistKeys)
	if err != nil {
		return nil, err
	}
	for _, k := range order {
		a := byKey[k]
		_, artistKnown := known[store.Fold(a.Artist)]
		if opt.Tracks {
			if _, inLib, err := store.LocalTrackByName(ctx, f.DB, a.Artist, a.Track); err != nil {
				return nil, err
			} else if inLib || (artistKnown && !opt.KeepKnownArtists) {
				continue
			}
		} else if artistKnown {
			continue
		}
		a.Seeds = len(a.contrib)
		a.Because = topContributors(a.contrib, 3)
		a.Score = round2(a.Score)
		a.Tags = []store.TagCount{}
		res.Candidates = append(res.Candidates, a.Candidate)
	}
	slices.SortStableFunc(res.Candidates, func(x, y Candidate) int {
		return cmp.Or(cmp.Compare(y.Score, x.Score), cmp.Compare(y.Seeds, x.Seeds))
	})
	if res.Candidates == nil {
		res.Candidates = []Candidate{}
	}
	return res, nil
}

// AddTags fills Tags for the given candidates from Last.fm (cached).
func (f *Finder) AddTags(ctx context.Context, cands []Candidate, max int) error {
	names := make([]string, len(cands))
	for i, c := range cands {
		names[i] = c.Artist
	}
	tags, err := f.ArtistTags(ctx, names)
	if err != nil {
		return err
	}
	for i := range cands {
		t := tags[store.Fold(cands[i].Artist)]
		if len(t) > max {
			t = t[:max]
		}
		if t != nil {
			cands[i].Tags = t
		}
	}
	return nil
}

func topContributors(m map[string]float64, n int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return cmp.Or(cmp.Compare(m[b], m[a]), cmp.Compare(a, b)) })
	if len(keys) > n {
		keys = keys[:n]
	}
	return keys
}

func round2(f float64) float64 {
	return float64(int64(f*100+0.5)) / 100
}

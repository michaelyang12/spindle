// Package discover finds music outside the library through Last.fm
// similarity, caching every lookup in the database.
package discover

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"math"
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

// MaxTagLookups bounds the Last.fm tag requests one AddTags call makes;
// further candidates get tags only from the cache.
const MaxTagLookups = 50

// ArtistTags returns Last.fm tags for artist names, fetching (and storing)
// those never looked up, or looked up before the refresh age (or any, with
// Refresh), at most lookups of them. A rate limit stops further fetching;
// it is returned as warning, not as an error. Other failures leave a name
// without tags.
func (f *Finder) ArtistTags(ctx context.Context, names []string, lookups int) (map[string][]store.TagCount, string, error) {
	keys := make([]string, len(names))
	warning := ""
	seen := map[string]bool{}
	for i, n := range names {
		keys[i] = store.Fold(n)
		if f.LastFM == nil || warning != "" || lookups <= 0 || seen[keys[i]] {
			continue
		}
		seen[keys[i]] = true
		fetch, ok, err := store.GetFetch(ctx, f.DB, store.MethodArtistTags, keys[i])
		if err != nil {
			return nil, "", err
		}
		if ok && !f.Refresh && time.Since(fetch.FetchedAt) < store.TagsRefreshAfter {
			continue
		}
		lookups--
		tags, name, err := f.LastFM.ArtistTopTags(ctx, n)
		var rl *lastfm.RateLimitError
		switch {
		case lastfm.IsNotFound(err):
			// Keep any tags from an earlier lookup, as the sync step does.
			if err := store.RecordFetch(ctx, f.DB, store.MethodArtistTags, keys[i], "not_found", ""); err != nil {
				return nil, "", err
			}
			continue
		case errors.Is(err, lastfm.ErrBadKey), ctx.Err() != nil:
			return nil, "", err
		case errors.As(err, &rl), lastfm.IsUnavailable(err):
			warning = "Last.fm stopped answering while fetching tags, so some candidates have none; rerun later"
			continue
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
			return store.RecordFetch(ctx, tx, store.MethodArtistTags, keys[i], "ok", name)
		})
		if err != nil {
			return nil, "", err
		}
	}
	tags, err := store.ArtistTags(ctx, f.DB, keys)
	return tags, warning, err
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
	Artist string `json:"artist"`
	// Track is empty when discovering artists.
	Track     string           `json:"track"`
	Score     float64          `json:"score"`
	SeedCount int              `json:"seed_count"`
	Because   []string         `json:"because"`
	Tags      []store.TagCount `json:"lastfm_tags"`
}

// Options controls Discover.
type Options struct {
	// Tracks returns similar tracks instead of artists.
	Tracks bool
	// KeepKnownArtists keeps tracks by artists already in the library (only
	// with Tracks; the tracks themselves are still new).
	KeepKnownArtists bool
}

// SeedStatus is a seed and what Last.fm returned for it.
type SeedStatus struct {
	Seed
	// Similar is how many similar entries Last.fm has (0 when it does not
	// know the seed).
	Similar int `json:"similar"`
	// Error is set when the lookup failed.
	Error string `json:"error,omitempty"`
}

type Result struct {
	Seeds      []SeedStatus `json:"seeds"`
	Candidates []Candidate  `json:"candidates"`
}

// Discover gathers similar artists or tracks for every seed and keeps those
// not in the library, scoring each by the sum of seed weight x match. Seed
// lookups that fail are reported and skipped; key, rate-limit and outage
// errors stop the search. Seeds themselves are never candidates.
func (f *Finder) Discover(ctx context.Context, seeds []Seed, opt Options) (*Result, error) {
	res := &Result{}
	seedKeys := map[string]bool{}
	for _, sd := range seeds {
		if opt.Tracks {
			seedKeys[store.SimilarKey(sd.Artist, sd.Track)] = true
		} else {
			seedKeys[store.SimilarKey(sd.Artist, "")] = true
		}
	}
	type acc struct {
		Candidate
		contrib map[string]float64
	}
	byKey := map[string]*acc{}
	var order []string
	unavailable := 0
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
		case lastfm.IsUnavailable(err):
			// One seed Last.fm keeps failing on is skipped; two in a row
			// mean Last.fm is down.
			if unavailable++; unavailable >= 2 {
				return nil, err
			}
			res.Seeds = append(res.Seeds, SeedStatus{Seed: sd, Error: err.Error()})
			continue
		case err != nil:
			unavailable = 0
			res.Seeds = append(res.Seeds, SeedStatus{Seed: sd, Error: err.Error()})
			continue
		}
		unavailable = 0
		res.Seeds = append(res.Seeds, SeedStatus{Seed: sd, Similar: len(items)})
		for _, it := range items {
			key := store.SimilarKey(it.Artist, it.Track)
			if seedKeys[key] {
				continue
			}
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
		a.SeedCount = len(a.contrib)
		a.Because = topContributors(a.contrib, 3)
		a.Score = math.Round(a.Score*100) / 100
		a.Tags = []store.TagCount{}
		res.Candidates = append(res.Candidates, a.Candidate)
	}
	slices.SortStableFunc(res.Candidates, func(x, y Candidate) int {
		return cmp.Or(cmp.Compare(y.Score, x.Score), cmp.Compare(y.SeedCount, x.SeedCount))
	})
	if res.Candidates == nil {
		res.Candidates = []Candidate{}
	}
	return res, nil
}

// AddTags fills Tags for the given candidates from Last.fm (cached), at
// most max tags each and MaxTagLookups requests in all. It returns a
// warning when a rate limit cut the fetching short.
func (f *Finder) AddTags(ctx context.Context, cands []Candidate, max int) (string, error) {
	names := make([]string, len(cands))
	for i, c := range cands {
		names[i] = c.Artist
	}
	tags, warning, err := f.ArtistTags(ctx, names, MaxTagLookups)
	if err != nil {
		return "", err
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
	return warning, nil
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

package syncer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/michaelyang12/spindle/internal/lastfm"
	"github.com/michaelyang12/spindle/internal/store"
)

const (
	DefaultTagLookups = store.DefaultTagLookups
	TagsRefreshAfter  = store.TagsRefreshAfter
)

// syncTags fetches Last.fm top tags for library artists, then for tracks
// (highest affinity first), within a per-run budget. Lookups that find
// nothing are remembered, so they are not repeated until the refresh age.
func (s *Syncer) syncTags(ctx context.Context, st *step) error {
	if s.LastFM == nil {
		// Not a warning: the hourly job would repeat it every run. profile
		// and sync status point at the missing key.
		st.counts["tags_skipped"] = 1
		s.logf("tags: no Last.fm API key, so no tags (genres): spindle config set lastfm_api_key <key>")
		return nil
	}
	before := s.LastFM.Requests()
	defer func() {
		st.counts["lastfm_requests"] = int(s.LastFM.Requests() - before)
		if a, t, err := store.CountUntagged(ctx, s.DB); err == nil {
			st.counts["artists_untagged"], st.counts["tracks_untagged"] = a, t
		}
	}()
	stale := time.Now().Add(-TagsRefreshAfter)
	budget := s.TagLookups
	fails := 0
	artists, err := store.ArtistsNeedingTags(ctx, s.DB, stale, budget)
	if err != nil {
		return err
	}
	for _, a := range artists {
		tags, name, err := s.LastFM.ArtistTopTags(ctx, a.Artist)
		if done, err := s.recordTags(ctx, st, &fails, store.MethodArtistTags, a, name, tags, err, func(tx *sql.Tx, tc []store.TagCount) error {
			return store.SaveArtistTags(ctx, tx, a.Key, tc)
		}); err != nil || done {
			return err
		}
		budget--
	}
	if budget <= 0 {
		return nil
	}
	tracks, err := store.TracksNeedingTags(ctx, s.DB, stale, budget)
	if err != nil {
		return err
	}
	for _, t := range tracks {
		tags, err := s.LastFM.TrackTopTags(ctx, t.Artist, t.Track)
		if done, err := s.recordTags(ctx, st, &fails, store.MethodTrackTags, t, "", tags, err, func(tx *sql.Tx, tc []store.TagCount) error {
			return store.SaveTrackTags(ctx, tx, t.Key, tc)
		}); err != nil || done {
			return err
		}
	}
	return nil
}

// A step gives up for this run after maxUnavailable lookups in a row fail on
// Last.fm's side (each after the client's retries), or maxFailures fail in
// any way (bad responses, HTML from a proxy).
const (
	maxUnavailable = 2
	maxFailures    = 3
)

// recordTags stores one lookup's outcome. It returns done=true when the step
// should stop quietly, and an error when it should fail. fails counts
// consecutive failed lookups.
func (s *Syncer) recordTags(ctx context.Context, st *step, fails *int, method string, target store.TagTarget, name string,
	tags []lastfm.Tag, err error, save func(*sql.Tx, []store.TagCount) error) (bool, error) {
	var lerr *lastfm.Error
	var rl *lastfm.RateLimitError
	var derr *lastfm.DecodeError
	what := target.Artist
	if target.Track != "" {
		what += " - " + target.Track
	}
	switch {
	case lastfm.IsNotFound(err):
		*fails = 0
		st.counts["tags_not_found"]++
		return false, store.RecordFetch(ctx, s.DB, method, target.Key, "not_found", "")
	case errors.Is(err, lastfm.ErrBadKey), errors.As(err, &rl), ctx.Err() != nil:
		return true, err
	case errors.As(err, &lerr), errors.As(err, &derr):
		st.counts["tag_errors"]++
		*fails++
		if *fails >= maxFailures || lastfm.IsUnavailable(err) && *fails >= maxUnavailable {
			return true, fmt.Errorf("Last.fm unavailable (%d lookups failed in a row), stopping until the next run: %w", *fails, err)
		}
		st.warn("Last.fm %s %q: %v", method, what, err)
		return false, nil
	case err != nil:
		return true, err
	}
	*fails = 0
	tc := make([]store.TagCount, len(tags))
	for i, t := range tags {
		tc[i] = store.TagCount{Name: t.Name, Count: t.Count}
	}
	if method == store.MethodArtistTags {
		st.counts["artist_tags_fetched"]++
	} else {
		st.counts["track_tags_fetched"]++
	}
	return false, s.DB.Tx(ctx, func(tx *sql.Tx) error {
		if err := save(tx, tc); err != nil {
			return err
		}
		return store.RecordFetch(ctx, tx, method, target.Key, "ok", name)
	})
}

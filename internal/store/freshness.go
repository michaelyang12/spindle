package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
)

// Sync bookkeeping keys in sync_state that freshness reads; the sync steps
// write them (see syncer).
const (
	// TopCapturedKey is when top items were last read from Spotify.
	TopCapturedKey = "top.captured_at"
	// PlaylistListReadKey is when the list of the user's playlists was last
	// read in full.
	PlaylistListReadKey = "playlists.list_read_at"
)

// StepOKKey is the sync_state key of when step last finished without
// error (MilliTime; RFC 3339 seconds in older databases).
func StepOKKey(step string) string { return "step." + step + ".ok_at" }

// StepErrorKey is the sync_state key of the error code step last failed
// with since its last success; the step deletes it when it succeeds.
func StepErrorKey(step string) string { return "step." + step + ".last_error" }

// Freshness reports how old each of kinds is at now (guarantee G1), in the
// shape of meta.freshness; with no kinds it reports every kind. Each kind
// is derived from what sync recorded:
//
//   - read_at: when the step that reads the kind (contract.KindStep) last
//     finished without error; for top, when top items were last read
//     (top.captured_at), since older versions marked top's step ok without
//     reading. Skipped steps never move it.
//   - due_at: read_at plus the step's minimum interval
//     (contract.StepMinInterval: plays 0, library and playlists 12 h, top
//     20 h); null when never read.
//   - blocked_until: the latest end among the back-offs in force at now
//     that hold the step's own bucket (an app-wide one holds every bucket);
//     null when none does.
//   - last_error: the error code the step last failed with, kept until it
//     next succeeds.
//
// plays adds newest_item_at (the newest stored play); playlists adds
// list_read_at (when the list of playlists was last read in full) and
// oldest_item_read_at (the least recent read among the user's current
// playlists); artist_details is {pending, paused}: artists not yet looked
// up, and whether lookups are held back (a catalog back-off, or Spotify
// returning no genres).
func Freshness(ctx context.Context, q Querier, now time.Time, kinds ...string) (*contract.Freshness, error) {
	if len(kinds) == 0 {
		kinds = contract.DataKinds
	}
	backoffs, err := ReadBackoffs(ctx, q, now)
	if err != nil {
		return nil, err
	}
	out := &contract.Freshness{Kinds: map[string]any{}}
	for _, kind := range kinds {
		if out.Kinds[kind], err = kindFreshness(ctx, q, kind, backoffs); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// EmptyFreshness is Freshness when there is no database yet: every kind
// never read, nothing pending.
func EmptyFreshness(kinds ...string) *contract.Freshness {
	if len(kinds) == 0 {
		kinds = contract.DataKinds
	}
	out := &contract.Freshness{Kinds: map[string]any{}}
	for _, kind := range kinds {
		switch kind {
		case "plays":
			out.Kinds[kind] = contract.PlaysFreshness{}
		case "playlists":
			out.Kinds[kind] = contract.PlaylistsFreshness{}
		case "artist_details":
			out.Kinds[kind] = contract.ArtistDetailsFreshness{}
		default:
			out.Kinds[kind] = contract.FreshnessKind{}
		}
	}
	return out
}

func kindFreshness(ctx context.Context, q Querier, kind string, backoffs []Backoff) (any, error) {
	if kind == "artist_details" {
		return artistDetails(ctx, q, backoffs)
	}
	step := contract.KindStep(kind)
	if step == "" {
		return nil, errors.New("unknown data kind " + kind)
	}
	base, err := stepFreshness(ctx, q, step, backoffs)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "plays":
		newest, err := scanText(ctx, q, `SELECT max(played_at) FROM plays`)
		return contract.PlaysFreshness{FreshnessKind: base, NewestItemAt: contract.StoredTimeOrNull(newest)}, err
	case "playlists":
		list, err := getState(ctx, q, PlaylistListReadKey)
		if err != nil {
			return nil, err
		}
		if list == "" && base.ReadAt != nil {
			list = *base.ReadAt
		}
		oldest, err := scanText(ctx, q, `SELECT min(fetched_at) FROM playlists
			WHERE removed_at IS NULL AND owner_id = (SELECT value FROM sync_state WHERE key = 'me.id')`)
		return contract.PlaylistsFreshness{FreshnessKind: base, ListReadAt: contract.StoredTimeOrNull(list),
			OldestItemReadAt: contract.StoredTimeOrNull(oldest)}, err
	}
	return base, nil
}

// stepFreshness is the freshness every kind step reads shares.
func stepFreshness(ctx context.Context, q Querier, step string, backoffs []Backoff) (contract.FreshnessKind, error) {
	var out contract.FreshnessKind
	read, err := StepReadAt(ctx, q, step)
	if err != nil {
		return out, err
	}
	if !read.IsZero() {
		out.ReadAt = contract.TimeOrNull(read)
		out.DueAt = contract.TimeOrNull(read.Add(contract.StepMinInterval[step]))
	}
	var blocked time.Time
	for _, b := range backoffs {
		if b.Blocks(contract.StepBuckets[step][0]) && b.Until.After(blocked) {
			blocked = b.Until
		}
	}
	out.BlockedUntil = contract.TimeOrNull(blocked)
	code, err := getState(ctx, q, StepErrorKey(step))
	if code != "" {
		c := contract.Code(code)
		out.LastError = &c
	}
	return out, err
}

// StepReadAt is when step last read its data from Spotify; zero when it
// never did.
func StepReadAt(ctx context.Context, q Querier, step string) (time.Time, error) {
	key := StepOKKey(step)
	if step == "top" {
		key = TopCapturedKey
	}
	v, err := getState(ctx, q, key)
	if err != nil || v == "" {
		return time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, nil
	}
	return t, nil
}

func artistDetails(ctx context.Context, q Querier, backoffs []Backoff) (contract.ArtistDetailsFreshness, error) {
	var out contract.ArtistDetailsFreshness
	var err error
	if out.Pending, err = countArtistsToFetch(ctx, q); err != nil {
		return out, err
	}
	out.Paused = slices.ContainsFunc(backoffs, func(b Backoff) bool { return b.Blocks(spotify.BucketCatalog) })
	if !out.Paused {
		out.Paused, err = GenresLookEmpty(ctx, q)
	}
	return out, err
}

func getState(ctx context.Context, q Querier, key string) (string, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM sync_state WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// scanText runs a query returning one nullable text value ("" for NULL).
func scanText(ctx context.Context, q Querier, query string) (string, error) {
	var v sql.NullString
	err := q.QueryRowContext(ctx, query).Scan(&v)
	return v.String, err
}

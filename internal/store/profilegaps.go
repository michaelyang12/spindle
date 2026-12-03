package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
)

// Gap codes (urn:spindle:profile:2#/$defs/GapCode).
const (
	GapLibraryEmpty         = "library_empty"
	GapNoPlays              = "no_plays"
	GapNothingTagged        = "nothing_tagged"
	GapPlaysMaybeMissed     = "plays_maybe_missed"
	GapNoTopData            = "no_top_data"
	GapTopRangeEmpty        = "top_range_empty"
	GapGenresUnavailable    = "genres_unavailable"
	GapArtistLookupsPending = "artist_lookups_pending"
)

// DefaultArtistLookups is sync's per-run artist lookup budget; the
// artist_lookups_pending gap cites it.
const DefaultArtistLookups = 100

// Gap is missing data that weakens the profile, with the actions that
// fill it.
type Gap struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Details map[string]any    `json:"details"`
	Actions []contract.Action `json:"actions"`
}

// recentPlayGaps are the play gaps detected in the PlayGapDays before
// asOf, in contract timestamps.
func recentPlayGaps(ctx context.Context, q Querier, asOf time.Time) (contract.List[PlayGap], error) {
	gaps, err := PlayGaps(ctx, q)
	if err != nil {
		return contract.List[PlayGap]{}, err
	}
	from, to := asOf.AddDate(0, 0, -PlayGapDays), asOf
	out := []PlayGap{}
	for _, g := range gaps {
		at, err := time.Parse(time.RFC3339Nano, g.DetectedAt)
		if err != nil || at.Before(from) || at.After(to) {
			continue
		}
		out = append(out, PlayGap{After: contract.StoredTime(g.After), Before: contract.StoredTime(g.Before),
			DetectedAt: contract.StoredTime(g.DetectedAt)})
	}
	slices.SortFunc(out, func(a, b PlayGap) int {
		return cmp.Or(cmp.Compare(a.After, b.After), cmp.Compare(a.Before, b.Before))
	})
	return contract.Complete(out, OrderPlayGaps), nil
}

// gapSpec is a gap before its actions are built: each fix is a command
// line and a note.
type gapSpec struct {
	code, message string
	details       map[string]any
	fixes         [][2]string
}

func profileGaps(ctx context.Context, q Querier, p *Profile, actions ActionsFunc) (contract.List[Gap], error) {
	specs := []gapSpec{}
	add := func(code, message string, details map[string]any, fixes ...[2]string) {
		if details == nil {
			details = map[string]any{}
		}
		specs = append(specs, gapSpec{code: code, message: message, details: details, fixes: fixes})
	}
	if p.Library.SavedTrackCount == 0 && p.Library.PlaylistCount == 0 {
		add(GapLibraryEmpty, "the library is empty", nil, [2]string{"spindle sync", "read the library from Spotify"})
	}
	if p.Plays.PlayCount == 0 {
		add(GapNoPlays, "no plays recorded; Spotify only exposes the last 50, so hourly syncs keep them", nil,
			[2]string{"spindle sync --only plays", "read recent plays"},
			[2]string{"spindle schedule install", "install the hourly sync, once the person agrees"})
	}
	if p.TagCoverage.TaggedSubjectCount == 0 && p.Library.SavedTrackCount > 0 {
		add(GapNothingTagged, "nothing is tagged yet", nil,
			[2]string{"spindle vocab ls", "see the vocabulary"},
			[2]string{"spindle tag apply --help", "see how to tag in a batch"})
	}
	if n := p.PlayGaps.Total; n > 0 {
		add(GapPlaysMaybeMissed, fmt.Sprintf("plays may have been lost %s in the last %d days (50 or more between syncs), so play counts may be low",
			times(n), PlayGapDays), map[string]any{"gap_count": n},
			[2]string{"spindle schedule status", "check that the hourly sync runs"})
	}
	sizes, err := latestCaptureSizes(ctx, q)
	if err != nil {
		return contract.List[Gap]{}, err
	}
	if len(sizes) == 0 {
		add(GapNoTopData, "no top artists or tracks captured", nil,
			[2]string{"spindle sync --only top --full", "read Spotify's top artists and tracks"})
	}
	for _, kind := range []string{"artist", "track"} {
		for _, r := range TopRanges {
			if size, ok := sizes[kind+"/"+r]; ok && size == 0 {
				add(GapTopRangeEmpty, fmt.Sprintf("Spotify has no top %ss for %s yet", kind, r), map[string]any{"kind": kind, "range": r})
			}
		}
	}
	empty, err := GenresLookEmpty(ctx, q)
	if err != nil {
		return contract.List[Gap]{}, err
	}
	pending, err := countArtistsToFetch(ctx, q)
	if err != nil {
		return contract.List[Gap]{}, err
	}
	switch {
	case empty:
		add(GapGenresUnavailable, "Spotify returns no genres for artists (development mode); genres come only from genre tags", nil,
			[2]string{"spindle vocab ls", "see the genre tags in the vocabulary"})
	case pending > 0:
		add(GapArtistLookupsPending, fmt.Sprintf("%d artists not looked up yet (genres); each sync looks up %d", pending, DefaultArtistLookups),
			map[string]any{"pending_count": pending, "per_run": DefaultArtistLookups},
			[2]string{"spindle sync", "look more artists up"})
	}
	gaps := make([]Gap, 0, len(specs))
	for _, s := range specs {
		acts := []contract.Action{}
		if actions != nil {
			for _, f := range s.fixes {
				acts = append(acts, actions(f[0], f[1])...)
			}
		}
		gaps = append(gaps, Gap{Code: s.code, Message: s.message, Details: s.details, Actions: acts})
	}
	slices.SortStableFunc(gaps, func(a, b Gap) int {
		return cmp.Or(cmp.Compare(a.Code, b.Code), cmp.Compare(detail(a, "kind"), detail(b, "kind")),
			cmp.Compare(detail(a, "range"), detail(b, "range")))
	})
	return contract.Complete(gaps, OrderGaps), nil
}

func detail(g Gap, key string) string {
	s, _ := g.Details[key].(string)
	return s
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

// latestCaptureSizes maps "kind/range" to the size of its latest capture.
func latestCaptureSizes(ctx context.Context, q Querier) (map[string]int, error) {
	type row struct {
		key  string
		size int
	}
	rows, err := scanAll(ctx, q, `SELECT kind || '/' || range, size FROM top_captures c
		WHERE captured_at = (SELECT max(captured_at) FROM top_captures WHERE kind = c.kind AND range = c.range)`, nil,
		func(r *sql.Rows) (row, error) {
			var x row
			return x, r.Scan(&x.key, &x.size)
		})
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(rows))
	for _, r := range rows {
		out[r.key] = r.size
	}
	return out, nil
}

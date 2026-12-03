package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
)

// Audit is the data of urn:spindle:audit:2: duplicates in the user's
// playlists, liked songs in no playlist, stale playlists, and the
// playlists the stale check could not judge. Each list is one page.
type Audit struct {
	StaleDays    int                            `json:"stale_days"`
	Duplicates   contract.List[Duplicate]       `json:"duplicates"`
	Unplaylisted contract.List[Unplaylisted]    `json:"unplaylisted"`
	Stale        contract.List[StalePlaylist]   `json:"stale"`
	Skipped      contract.List[SkippedPlaylist] `json:"skipped"`
}

// Duplicate kinds.
const (
	SameTrack = "same_track"
	SameSong  = "same_song"
)

// Duplicate is a group of entries of one playlist that are the same track
// (same URI) or the same song from different releases.
type Duplicate struct {
	Playlist contract.PlaylistRef     `json:"playlist"`
	Kind     string                   `json:"kind"`
	Copies   []contract.PlaylistEntry `json:"copies"`
}

// Unplaylisted is a liked song in none of the user's playlists.
type Unplaylisted struct {
	Track   contract.TrackRef `json:"track"`
	SavedAt string            `json:"saved_at"`
}

// Stale reasons.
const (
	StaleEmpty    = "empty"
	StaleInactive = "inactive"
)

// StalePlaylist is an empty playlist, or one nothing was added to for the
// stale days. LastAddedAt and DaysSinceAdded are null for empty ones.
type StalePlaylist struct {
	Playlist       contract.PlaylistRef `json:"playlist"`
	Reason         string               `json:"reason"`
	LastAddedAt    *string              `json:"last_added_at"`
	DaysSinceAdded *int                 `json:"days_since_added"`
}

// Reasons the stale check skips a playlist.
const (
	SkipNeverRead    = "never_read"
	SkipNoAddedDates = "no_added_dates"
)

// SkippedPlaylist is a playlist the stale check could not judge.
type SkippedPlaylist struct {
	Playlist contract.PlaylistRef `json:"playlist"`
	Reason   string               `json:"reason"`
}

// The declared orders of the audit's lists.
var (
	DuplicatesOrder   = []string{"playlist.name_key", "playlist.id", "first_position"}
	UnplaylistedOrder = []string{"-saved_at", "id"}
	StaleOrder        = []string{"reason", "last_added_at", "name_key", "id"}
	SkippedOrder      = []string{"name_key", "id"}
)

// AuditOptions are the audit's inputs. A playlist is inactive when nothing
// was added to it for StaleDays before AsOf. Each list is cut to Limit
// items (0 for no cap) after skipping Offset.
type AuditOptions struct {
	StaleDays     int
	AsOf          time.Time
	Limit, Offset int
}

// BuildAudit runs the audit over the user's playlists still in the library.
func BuildAudit(ctx context.Context, q Querier, o AuditOptions) (*Audit, error) {
	dups, err := auditDuplicates(ctx, q, o.Limit, o.Offset)
	if err != nil {
		return nil, err
	}
	orphans, err := auditUnplaylisted(ctx, q, o.Limit, o.Offset)
	if err != nil {
		return nil, err
	}
	stale, skipped, err := auditStale(ctx, q, o.StaleDays, o.AsOf)
	if err != nil {
		return nil, err
	}
	return &Audit{
		StaleDays:    o.StaleDays,
		Duplicates:   dups,
		Unplaylisted: orphans,
		Stale:        contract.Page(stale, o.Limit, o.Offset, StaleOrder),
		Skipped:      contract.Page(skipped, o.Limit, o.Offset, SkippedOrder),
	}, nil
}

// auditUnplaylisted lists one page of the liked songs in no playlist of the
// library, newest saves first.
func auditUnplaylisted(ctx context.Context, q Querier, limit, offset int) (contract.List[Unplaylisted], error) {
	const orphan = ` FROM saved_tracks s JOIN tracks t ON t.id = s.track_id
		WHERE NOT EXISTS (SELECT 1 FROM playlist_current c WHERE c.track_id = s.track_id)`
	var total int
	if err := q.QueryRowContext(ctx, `SELECT count(*)`+orphan).Scan(&total); err != nil {
		return contract.List[Unplaylisted]{}, err
	}
	sqlLimit := limit
	if sqlLimit <= 0 {
		sqlLimit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT t.id, s.added_at`+orphan+` ORDER BY s.added_at DESC, t.id LIMIT ? OFFSET ?`, sqlLimit, offset)
	if err != nil {
		return contract.List[Unplaylisted]{}, err
	}
	type row struct{ id, saved string }
	var page []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.saved); err != nil {
			rows.Close()
			return contract.List[Unplaylisted]{}, err
		}
		page = append(page, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return contract.List[Unplaylisted]{}, err
	}
	items := make([]Unplaylisted, len(page))
	for i, r := range page {
		t, err := trackRefOf(ctx, q, r.id)
		if err != nil {
			return contract.List[Unplaylisted]{}, err
		}
		items[i] = Unplaylisted{Track: t, SavedAt: contract.StoredTime(r.saved)}
	}
	return contract.NewList(items, total, limit, offset, UnplaylistedOrder), nil
}

// auditStale judges every playlist still in the library: empty, inactive
// for staleDays before asOf, or skipped. Both lists are whole and in their
// declared orders.
func auditStale(ctx context.Context, q Querier, staleDays int, asOf time.Time) ([]StalePlaylist, []SkippedPlaylist, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+playlistRefCols+`, p.snapshot_id IS NOT NULL,
			(SELECT count(*) FROM playlist_items i WHERE i.playlist_id = p.id), coalesce(`+lastAddedSQL+`, ''), match_key(p.name)
		FROM playlists p WHERE p.removed_at IS NULL`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	type judged struct {
		stale   StalePlaylist
		nameKey string
	}
	var stale, skipped []judged
	cutoff := asOf.UTC().AddDate(0, 0, -staleDays)
	for rows.Next() {
		var ref contract.PlaylistRef
		var public sql.NullBool
		var read bool
		var entries int
		var last, nameKey string
		if err := rows.Scan(append(playlistRefDest(&ref, &public), &read, &entries, &last, &nameKey)...); err != nil {
			return nil, nil, err
		}
		ref = finishPlaylistRef(ref, public)
		switch {
		case !read:
			skipped = append(skipped, judged{StalePlaylist{Playlist: ref, Reason: SkipNeverRead}, nameKey})
		case entries == 0:
			stale = append(stale, judged{StalePlaylist{Playlist: ref, Reason: StaleEmpty}, nameKey})
		case last == "":
			skipped = append(skipped, judged{StalePlaylist{Playlist: ref, Reason: SkipNoAddedDates}, nameKey})
		default:
			at, err := time.Parse(time.RFC3339Nano, last)
			if err != nil || !at.Before(cutoff) {
				continue
			}
			days := int(asOf.Sub(at) / (24 * time.Hour))
			s := contract.Time(at)
			stale = append(stale, judged{StalePlaylist{Playlist: ref, Reason: StaleInactive, LastAddedAt: &s, DaysSinceAdded: &days}, nameKey})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	byName := func(a, b judged) int {
		return cmp.Or(cmp.Compare(a.nameKey, b.nameKey), cmp.Compare(a.stale.Playlist.ID, b.stale.Playlist.ID))
	}
	// empty sorts before inactive, and the null last_added_at of an empty
	// playlist before every date.
	slices.SortFunc(stale, func(a, b judged) int {
		return cmp.Or(cmp.Compare(a.stale.Reason, b.stale.Reason), cmp.Compare(staleDate(a.stale), staleDate(b.stale)), byName(a, b))
	})
	slices.SortFunc(skipped, byName)
	outStale := make([]StalePlaylist, len(stale))
	for i, j := range stale {
		outStale[i] = j.stale
	}
	outSkipped := make([]SkippedPlaylist, len(skipped))
	for i, j := range skipped {
		outSkipped[i] = SkippedPlaylist{Playlist: j.stale.Playlist, Reason: j.stale.Reason}
	}
	return outStale, outSkipped, nil
}

// staleDate is a stale playlist's last_added_at, "" (before every date) when null.
func staleDate(s StalePlaylist) string {
	if s.LastAddedAt == nil {
		return ""
	}
	return *s.LastAddedAt
}

// trackRefOf loads a stored track's reference.
func trackRefOf(ctx context.Context, q Querier, id string) (contract.TrackRef, error) {
	t := contract.TrackRef{Type: "track", ID: id, URI: "spotify:track:" + id}
	var albumID, album, date sql.NullString
	var dur sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT t.name, t.album_id, al.name, al.release_date, t.duration_ms
		FROM tracks t LEFT JOIN albums al ON al.id = t.album_id WHERE t.id = ?`, id).Scan(&t.Name, &albumID, &album, &date, &dur)
	if err != nil {
		return t, err
	}
	if albumID.Valid && album.Valid {
		b := contract.NewAlbumBrief(albumID.String, album.String, releaseYear(date))
		t.Album = &b
	}
	if dur.Valid {
		d := int(dur.Int64)
		t.DurationMS = &d
	}
	t.Artists, err = ArtistRefs(ctx, q, "track_artists", id)
	return t, err
}

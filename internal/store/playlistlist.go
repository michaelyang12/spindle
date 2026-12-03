package store

import (
	"context"
	"database/sql"

	"github.com/michaelyang12/spindle/internal/contract"
)

// PlaylistListing is one playlist of playlist ls (urn:spindle:playlist.ls:2
// PlaylistInfo): its reference plus the stored metadata.
type PlaylistListing struct {
	contract.PlaylistRef
	Description      *string `json:"description"`
	Collaborative    bool    `json:"collaborative"`
	CreatedBySpindle bool    `json:"created_by_spindle"`
	SnapshotID       *string `json:"snapshot_id"`
	LastAddedAt      *string `json:"last_added_at"`
	FetchedAt        *string `json:"fetched_at"`
}

// PlaylistLsOrder is the declared order of playlist ls; name_key is the
// playlist's match key.
var PlaylistLsOrder = []string{"-managed", "name_key", "id"}

// playlistRefCols select a playlist p's reference, as PlaylistRefOf builds
// it; scanPlaylistRef reads them.
const playlistRefCols = `p.id, p.name, p.managed, p.total, p.public`

func playlistRefDest(r *contract.PlaylistRef, public *sql.NullBool) []any {
	return []any{&r.ID, &r.Name, &r.Managed, &r.TrackCount, public}
}

func finishPlaylistRef(r contract.PlaylistRef, public sql.NullBool) contract.PlaylistRef {
	r.Type, r.URI = "playlist", "spotify:playlist:"+r.ID
	if public.Valid {
		b := public.Bool
		r.Public = &b
	}
	return r
}

// lastAddedSQL is the newest added_at among a playlist p's stored entries.
const lastAddedSQL = `(SELECT max(i.added_at) FROM playlist_items i WHERE i.playlist_id = p.id AND i.added_at <> '')`

// ListPlaylists lists one page of the user's playlists still in the
// library (only managed ones with managedOnly) in PlaylistLsOrder; limit 0
// is no cap.
func ListPlaylists(ctx context.Context, q Querier, managedOnly bool, limit, offset int) (contract.List[PlaylistListing], error) {
	where := ` WHERE p.removed_at IS NULL`
	if managedOnly {
		where += ` AND p.managed = 1`
	}
	var total int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM playlists p`+where).Scan(&total); err != nil {
		return contract.List[PlaylistListing]{}, err
	}
	sqlLimit := limit
	if sqlLimit <= 0 {
		sqlLimit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT `+playlistRefCols+`, p.description, p.collaborative, p.created_by_spindle,
			p.snapshot_id, `+lastAddedSQL+`, p.fetched_at
		FROM playlists p`+where+` ORDER BY p.managed DESC, match_key(p.name), p.id LIMIT ? OFFSET ?`, sqlLimit, offset)
	if err != nil {
		return contract.List[PlaylistListing]{}, err
	}
	defer rows.Close()
	var out []PlaylistListing
	for rows.Next() {
		var p PlaylistListing
		var public sql.NullBool
		var desc string
		var snapshot, last, fetched sql.NullString
		dst := append(playlistRefDest(&p.PlaylistRef, &public), &desc, &p.Collaborative, &p.CreatedBySpindle, &snapshot, &last, &fetched)
		if err := rows.Scan(dst...); err != nil {
			return contract.List[PlaylistListing]{}, err
		}
		p.PlaylistRef = finishPlaylistRef(p.PlaylistRef, public)
		// spindle stores Spotify's null description as "", so it is never null.
		p.Description = &desc
		if snapshot.Valid && snapshot.String != "" {
			p.SnapshotID = &snapshot.String
			// fetched_at is when the playlist was last read; once its entries
			// are stored, that read confirmed them (same snapshot) or reread them.
			p.FetchedAt = contract.StoredTimeOrNull(fetched.String)
		}
		p.LastAddedAt = contract.StoredTimeOrNull(last.String)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return contract.List[PlaylistListing]{}, err
	}
	return contract.NewList(out, total, limit, offset, PlaylistLsOrder), nil
}

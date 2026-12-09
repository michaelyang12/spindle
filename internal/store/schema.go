package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
)

// tableDocs describes each table and view for `spindle schema`.
var tableDocs = map[string]string{
	"artists":          "Every artist seen. name_key is the folded name (lower case, no accents) used to match names. genres is a JSON array from Spotify (empty in development mode; genre tags in current_tags are the usual genre source). raw/fetched_at are set once the full artist object has been stored (raw keeps only what no column holds, such as images, followers and popularity); lookup_failed_at marks a failed per-artist lookup.",
	"albums":           "Every album seen; artists are in album_artists. raw keeps the parts of Spotify's album JSON no column or table holds (images with cover art URLs, release_date_precision; for full album objects, is_full=1 for saved albums, also label, copyrights, external_ids and the track listing).",
	"album_artists":    "Album credits, in order.",
	"tracks":           "Every catalog track seen in your library, playlists, plays or top items; the album is album_id (albums) and the artists are in track_artists. raw keeps the parts of Spotify's track JSON no column or table holds (is_playable, restrictions, external IDs other than the ISRC). name_key is the folded name.",
	"track_artists":    "Track credits, in order (position 0 is the main artist).",
	"saved_tracks":     "Your Liked Songs, with when you saved each one.",
	"saved_albums":     "Albums saved to your library.",
	"followed_artists": "Artists you follow.",
	"playlists":        "Playlists you own (followed playlists are not synced). snapshot_id is the Spotify snapshot the stored items (playlist_items) were read at. managed=1 means spindle may edit it through plan apply. removed_at is set once it leaves your library. raw keeps the parts of Spotify's playlist JSON no column holds (images, the owner's display_name, the latest snapshot_id Spotify reported).",
	"plan_log":         "Plan applies, kept as the record of what spindle changed, and recent plan checks (a check is deleted once its plan is applied, or after 30 days). plan is the canonical plan JSON and plan_hash its SHA-256; status is ok, running or partial (an apply that stopped; rerunning plan apply resumes it); done of total Spotify requests made. state holds each playlist's snapshot, name, description and ordered track URIs (items) before the plan, which undo restores from, the requests, the expected result, created playlist IDs and the latest snapshots seen. Applies made by a scheduled job have file 'job:<name>' and are kept for 30 days.",
	"jobs":             "Scheduled jobs (spindle job add): source is the job file as given, definition the same with playlist names and params resolved to IDs, hash its SHA-256. state is disabled, enabled (spindle tick runs it when due) or paused (after repeated failures; spindle job enable resumes it). last_run_at, last_result (applied, nothing, over_limit, failed) and last_message describe the latest run; failures counts failed runs in a row. abandoned_plan_id: a stopped apply of the job up to this plan_log id is not resumed (made under an earlier definition, or its playlists changed since).",
	"job_runs":         "Job runs that did something: result applied (plan_id is the plan_log apply), over_limit (nothing applied; review_file is the plan written for review) or failed (message says why). added and removed count tracks. Runs that found nothing to do are not listed.",
	"job_tracks":       "Tracks each job's add steps put in (or found already in) a playlist; later runs leave them out, so a track removed from the playlist by hand stays out.",
	"playlist_items":   "Each playlist's current contents, one row per position (only the current version is kept). track_id is NULL for episodes, local files and unavailable items; name is stored for all of them; uri is NULL only when Spotify returned no item.",
	"playlist_current": "View: playlist_items of playlists still in your library, with the playlist's name and snapshot_id.",
	"sync_state":       "Sync cursors and bookkeeping (me.id, per-step results, ratelimit.until, compact.pending).",
	"plays":            "Listening history from recently-played. Spotify only exposes the last 50 plays (over 30 seconds, outside private sessions), so history starts at the first sync and gaps appear if more than 50 plays happen between syncs (sync records suspected gaps in sync_state key plays.gaps; see spindle sync status). played_at is UTC with milliseconds.",
	"top_items":        "Spotify's top artists and tracks (top 50 per range: short_term ~4 weeks, medium_term ~6 months, long_term ~1 year), kept as history. A new capture is stored only when the ranking changed; rank 1 is the top. captured_at is UTC with milliseconds.",
	"top_captures":     "One row per top-items capture, including empty ones (size 0, when Spotify returned nothing for the range).",
	"top_current":      "View: the latest capture of top_items per kind and range (no rows when the latest capture was empty).",
	"affinity_weights": "View: one row holding the weights track_affinity uses (see Notes below).",
	"tag_vocab":        "The fixed tag vocabulary for judgments: kind is mood, energy, context or genre; rank orders the energy scale (low 10 < mid 20 < high 30 < peak 40) and is NULL for other kinds. Renamed or dropped tags stay with retired_at set (replaced_by names a rename's new tag); live tags have retired_at NULL. Maintain with spindle vocab add, rename and rm.",
	"tag_alias":        "Other words that resolve to a vocabulary tag (chill -> calm). An alias is never itself a tag.",
	"judgments":        "Append-only history of judgments (UPDATE, DELETE and REPLACE are refused): op add or remove of a vocabulary tag, or a note, on a subject (subject_type track, artist, album or playlist; subject_id is its Spotify ID), with the reason given for adds and removes. Ordered by id.",
	"current_tags":     "View: tags currently on each subject (the latest add or remove per subject and tag is an add), with kind, energy rank, when and why it was added. Tags are not inherited; for tracks whose artist carries a tag: SELECT ta.track_id FROM current_tags c JOIN track_artists ta ON c.subject_type = 'artist' AND ta.artist_id = c.subject_id WHERE c.tag = 'funk'. Join track_affinity on track_id to rank tracks.",
	"track_affinity":   "View: one row per track with the signals behind its affinity (saved, playlists, album_saved, artist_followed, top ranks, plays, decayed_plays) and the weighted score. Higher means more yours.",
}

// AffinityFormula describes how track_affinity.score is computed, with the
// current weights filled in from the affinity_weights view.
func AffinityFormula(ctx context.Context, q Querier) (string, error) {
	var w struct {
		saved, perPlaylist, playlistCap, savedAlbum, followed, short, medium, long, perPlay, decay, playCap float64
	}
	err := q.QueryRowContext(ctx, `SELECT saved, per_playlist, playlist_cap, saved_album, followed_artist,
		top_short, top_medium, top_long, per_play, play_decay_days, play_cap FROM affinity_weights`).
		Scan(&w.saved, &w.perPlaylist, &w.playlistCap, &w.savedAlbum, &w.followed, &w.short, &w.medium, &w.long, &w.perPlay, &w.decay, &w.playCap)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("track_affinity.score = %g*saved + %g*min(playlists, %g) + %g*album_saved + %g*artist_followed"+
		" + %g*top(short_rank) + %g*top(medium_rank) + %g*top(long_rank) + %g*min(decayed_plays, %g),"+
		" where top(rank) = (51 - rank)/50 for a track in the latest top 50 of that range (else 0),"+
		" and decayed_plays sums exp(-age_days/%g) over the track's plays. Weights live in the affinity_weights view.",
		w.saved, w.perPlaylist, w.playlistCap, w.savedAlbum, w.followed, w.short, w.medium, w.long, w.perPlay, w.playCap, w.decay), nil
}

type ColumnInfo struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	NotNull bool   `json:"not_null,omitempty"`
	PK      bool   `json:"pk,omitempty"`
	Ref     string `json:"references,omitempty"`
}

type TableInfo struct {
	Name        string       `json:"name"`
	Kind        string       `json:"kind"`
	Description string       `json:"description"`
	Columns     []ColumnInfo `json:"columns"`
	SQL         string       `json:"sql,omitempty"`
}

// Describe lists the user-facing tables and views with their columns.
func Describe(ctx context.Context, q Querier) ([]TableInfo, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, type, sql FROM sqlite_schema
		WHERE type IN ('table', 'view') AND name NOT LIKE 'sqlite_%' ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	var out []TableInfo
	for rows.Next() {
		var t TableInfo
		var ddl sql.NullString
		if err := rows.Scan(&t.Name, &t.Kind, &ddl); err != nil {
			rows.Close()
			return nil, err
		}
		t.SQL = ddl.String
		t.Description = tableDocs[t.Name]
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Columns, err = columns(ctx, q, out[i].Name); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Kind == "table" && out[j].Kind == "view" })
	return out, nil
}

func columns(ctx context.Context, q Querier, table string) ([]ColumnInfo, error) {
	refs := map[string]string{}
	fk, err := q.QueryContext(ctx, `SELECT "from", "table", coalesce("to", '') FROM pragma_foreign_key_list(?)`, table)
	if err != nil {
		return nil, err
	}
	for fk.Next() {
		var from, to, col string
		if err := fk.Scan(&from, &to, &col); err != nil {
			fk.Close()
			return nil, err
		}
		if col == "" {
			col = "id"
		}
		refs[from] = to + "." + col
	}
	fk.Close()
	rows, err := q.QueryContext(ctx, `SELECT name, type, "notnull", pk FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ColumnInfo
	for rows.Next() {
		var c ColumnInfo
		var pk int
		if err := rows.Scan(&c.Name, &c.Type, &c.NotNull, &pk); err != nil {
			return nil, err
		}
		c.PK = pk > 0
		c.Ref = refs[c.Name]
		out = append(out, c)
	}
	return out, rows.Err()
}

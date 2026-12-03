package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
)

// tableDocs describes each table and view for `spindle schema`.
var tableDocs = map[string]string{
	"artists":          "Every artist seen. name_key is the folded name (lower case, no accents) used to match names. genres is a JSON array from Spotify (empty in development mode; genre tags in current_tags are the usual genre source). raw/fetched_at are set once the full artist object has been stored (raw keeps only what no column holds, such as images, followers and popularity); lookup_failed_at marks a failed per-artist lookup. match_key is the name's match key (version 2; the SQL function match_key(), see docs/contract/matching.md); artist_key is match_key without a leading \"the \" (artist_key()).",
	"albums":           "Every album seen; artists are in album_artists. raw keeps the parts of Spotify's album JSON no column or table holds (images with cover art URLs, release_date_precision; for full album objects, is_full=1 for saved albums, also label, copyrights, external_ids and the track listing). match_key is the name's match key (version 2; the SQL function match_key(), see docs/contract/matching.md); edition_key drops edition segments such as (Deluxe Edition) (edition_key()), root_key every bracketed part and everything after the first \" - \" (root_key()).",
	"album_artists":    "Album credits, in order.",
	"tracks":           "Every catalog track seen in your library, playlists, plays or top items; the album is album_id (albums) and the artists are in track_artists. raw keeps the parts of Spotify's track JSON no column or table holds (is_playable, restrictions, external IDs other than the ISRC). name_key is the folded name. match_key is the name's match key (version 2; the SQL function match_key(), see docs/contract/matching.md); edition_key drops edition segments such as - Remastered 2009 or (feat. X) (edition_key()), root_key every bracketed part and everything after the first \" - \" (root_key()).",
	"track_artists":    "Track credits, in order (position 0 is the main artist).",
	"saved_tracks":     "Your Liked Songs, with when you saved each one.",
	"saved_albums":     "Albums saved to your library.",
	"followed_artists": "Artists you follow.",
	"playlists":        "Playlists you own (followed playlists are not synced). snapshot_id is the Spotify snapshot the stored items (playlist_items) were read at. managed=1 means spindle may edit it through plan apply. removed_at is set once it leaves your library. raw keeps the parts of Spotify's playlist JSON no column holds (images, the owner's display_name, the latest snapshot_id Spotify reported). match_key is the name's match key (version 2; the SQL function match_key(), see docs/contract/matching.md).",
	"plan_log":         "Plan applies, kept as the record of what spindle changed, and recent plan checks (a check is deleted once its plan is applied, or after 30 days). plan is the plan file (format 1, with its rationale) and plan_hash its plan hash: SHA-256 of JCS(normalize(plan)), docs/contract/inputs.md; status is ok, running or partial (an apply that stopped; rerunning plan apply resumes it); error is why a stopped apply stopped and error_code its contract error code (null for rows from before spindle kept it); done of total Spotify requests made. state holds each playlist's snapshot, name, description and ordered track URIs (items) before the plan, which undo restores from, the requests, the expected result, created playlist IDs and the latest snapshots seen.",
	"playlist_items":   "Each playlist's current contents, one row per position (only the current version is kept). track_id is NULL for episodes, local files and unavailable items; name is stored for all of them; uri is NULL only when Spotify returned no item.",
	"playlist_current": "View: playlist_items of playlists still in your library, with the playlist's name and snapshot_id.",
	"sync_state":       "Sync cursors and bookkeeping: me.id; per step step.<step>.ok_at (last success), step.<step>.last_error (error code since then) and step.<step>.result (the last result, as sync reports it); sync.last_attempt; top.captured_at; playlists.list_read_at; back-offs under ratelimit[.<bucket>].until, reason, cause, recorded_at, retry_after and source; plays.gaps; compact.pending.",
	"plays":            "Listening history from recently-played. Spotify only exposes the last 50 plays (over 30 seconds, outside private sessions), so history starts at the first sync and gaps appear if more than 50 plays happen between syncs (sync records suspected gaps in sync_state key plays.gaps; see spindle sync status). played_at is UTC with milliseconds.",
	"top_items":        "Spotify's top artists and tracks (top 50 per range: short_term ~4 weeks, medium_term ~6 months, long_term ~1 year), kept as history. A new capture is stored only when the ranking changed; rank 1 is the top. captured_at is UTC with milliseconds.",
	"top_captures":     "One row per top-items capture, including empty ones (size 0, when Spotify returned nothing for the range).",
	"top_current":      "View: the latest capture of top_items per kind and range (no rows when the latest capture was empty).",
	"affinity_weights": "View: one row holding the weights track_affinity uses (see Notes below).",
	"tag_vocab":        "The fixed tag vocabulary for judgments: kind is mood, energy, context or genre; rank orders the energy scale (low 10 < mid 20 < high 30 < peak 40) and is NULL for other kinds. Renamed or dropped tags stay with retired_at set (replaced_by names a rename's new tag); live tags have retired_at NULL. Maintain with spindle vocab add, rename and rm.",
	"tag_alias":        "Other words that resolve to a vocabulary tag (chill -> calm). An alias is never itself a tag.",
	"judgment_causes":  "Why spindle generated a judgment (append-only, one row per generated judgment): cause energy_replaced (an energy tag removed because another was added), vocab_renamed, vocab_merged or vocab_retired (vocab rename and rm). cause_ref is the other tag involved: on a remove, the tag that replaced, renamed or absorbed it; on an add, the tag it was renamed or merged from; null for a retirement. A judgment with no row was requested; its reason is the caller's, never prefixed.",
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

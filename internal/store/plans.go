package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// PlanLog is one plan check or apply.
type PlanLog struct {
	ID         int64
	Action     string
	Hash       string
	Plan       string
	File       string
	Status     string
	State      string
	Done       int
	Total      int
	Error      string
	CreatedAt  string
	FinishedAt string
}

func InsertPlanLog(ctx context.Context, q execer, l *PlanLog) (int64, error) {
	var finished any
	if l.Status == "ok" {
		finished = Now()
	}
	res, err := q.ExecContext(ctx, `INSERT INTO plan_log (action, plan_hash, plan, file, status, state, done, total, error, created_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, l.Action, l.Hash, l.Plan, l.File, l.Status, l.State, l.Done, l.Total, nullString(l.Error), Now(), finished)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdatePlanLog records an apply's progress; a status other than running
// also records when it finished.
func UpdatePlanLog(ctx context.Context, q execer, id int64, status, state string, done int, errText string) error {
	var finished any
	if status != "running" {
		finished = Now()
	}
	_, err := q.ExecContext(ctx, `UPDATE plan_log SET status = ?, state = ?, done = ?, error = ?, finished_at = ? WHERE id = ?`,
		status, state, done, nullString(errText), finished, id)
	return err
}

const planLogCols = `id, action, plan_hash, plan, file, status, state, done, total, coalesce(error, ''), created_at, coalesce(finished_at, '')`

func scanPlanLog(row interface{ Scan(...any) error }) (*PlanLog, error) {
	var l PlanLog
	err := row.Scan(&l.ID, &l.Action, &l.Hash, &l.Plan, &l.File, &l.Status, &l.State, &l.Done, &l.Total, &l.Error, &l.CreatedAt, &l.FinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &l, err
}

// LatestPlanLog returns the newest check or apply of a plan, or nil.
func LatestPlanLog(ctx context.Context, q Querier, hash, action string) (*PlanLog, error) {
	return scanPlanLog(q.QueryRowContext(ctx, `SELECT `+planLogCols+` FROM plan_log WHERE plan_hash = ? AND action = ? ORDER BY id DESC LIMIT 1`, hash, action))
}

// PlanApplies returns every apply, newest first.
func PlanApplies(ctx context.Context, q Querier) ([]PlanLog, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+planLogCols+` FROM plan_log WHERE action = 'apply' ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanLog
	for rows.Next() {
		l, err := scanPlanLog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

// PlaylistInfo is a stored playlist's metadata.
type PlaylistInfo struct {
	ID               string `json:"id"`
	URI              string `json:"uri"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	Public           *bool  `json:"public"`
	Collaborative    bool   `json:"collaborative"`
	Managed          bool   `json:"managed"`
	CreatedBySpindle bool   `json:"created_by_spindle"`
	SnapshotID       string `json:"snapshot_id"`
	Tracks           int    `json:"tracks"`
	Snapshots        int    `json:"snapshots"`
	LastAdded        string `json:"last_added,omitempty"`
	FetchedAt        string `json:"fetched_at,omitempty"`
	RemovedAt        string `json:"removed_at,omitempty"`
}

const playlistInfoSQL = `SELECT p.id, p.name, p.description, p.public, p.collaborative, p.managed, p.created_by_spindle,
		coalesce(p.snapshot_id, ''),
		(SELECT count(*) FROM playlist_items i WHERE i.playlist_id = p.id AND i.snapshot_id = p.snapshot_id),
		(SELECT count(*) FROM playlist_snapshots s WHERE s.playlist_id = p.id),
		coalesce((SELECT max(i.added_at) FROM playlist_items i WHERE i.playlist_id = p.id AND i.snapshot_id = p.snapshot_id), ''),
		coalesce(p.fetched_at, ''), coalesce(p.removed_at, '')
	FROM playlists p`

func scanPlaylistInfo(row interface{ Scan(...any) error }) (PlaylistInfo, error) {
	var p PlaylistInfo
	var public sql.NullInt64
	err := row.Scan(&p.ID, &p.Name, &p.Description, &public, &p.Collaborative, &p.Managed, &p.CreatedBySpindle,
		&p.SnapshotID, &p.Tracks, &p.Snapshots, &p.LastAdded, &p.FetchedAt, &p.RemovedAt)
	if public.Valid {
		b := public.Int64 == 1
		p.Public = &b
	}
	p.URI = "spotify:playlist:" + p.ID
	return p, err
}

// GetPlaylistInfo returns a stored playlist, or a *NotFoundError.
func GetPlaylistInfo(ctx context.Context, q Querier, id string) (PlaylistInfo, error) {
	p, err := scanPlaylistInfo(q.QueryRowContext(ctx, playlistInfoSQL+` WHERE p.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, &NotFoundError{Kind: "playlist", Query: id, ByID: true}
	}
	return p, err
}

// ListPlaylists lists the user's playlists still in the library, managed
// ones first, then by name.
func ListPlaylists(ctx context.Context, q Querier, managedOnly bool, limit int, hint string) (List[PlaylistInfo], error) {
	where := ` WHERE p.removed_at IS NULL`
	if managedOnly {
		where += ` AND p.managed = 1`
	}
	var total int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM playlists p`+where).Scan(&total); err != nil {
		return List[PlaylistInfo]{}, err
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, playlistInfoSQL+where+` ORDER BY p.managed DESC, fold(p.name), p.id LIMIT ?`, limit)
	if err != nil {
		return List[PlaylistInfo]{}, err
	}
	defer rows.Close()
	var out []PlaylistInfo
	for rows.Next() {
		p, err := scanPlaylistInfo(rows)
		if err != nil {
			return List[PlaylistInfo]{}, err
		}
		out = append(out, p)
	}
	return NewList(out, total, hint), rows.Err()
}

// SetManaged opts a playlist in to (or out of) changes through plans. It
// reports whether the flag changed. A playlist needs stored items first, so
// plans and undo have a snapshot to work from.
func SetManaged(ctx context.Context, db *DB, id string, managed bool) (bool, error) {
	var changed bool
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		p, err := GetPlaylistInfo(ctx, tx, id)
		if err != nil {
			return err
		}
		if managed && p.SnapshotID == "" {
			return fmt.Errorf("playlist %s has no stored items yet; run spindle sync --only playlists first", p.Name)
		}
		if p.Managed == managed {
			return nil
		}
		changed = true
		_, err = tx.ExecContext(ctx, `UPDATE playlists SET managed = ? WHERE id = ?`, boolInt(managed), id)
		return err
	})
	return changed, err
}

// MarkCreated flags a playlist spindle created; such playlists are managed.
func MarkCreated(ctx context.Context, q execer, id string) error {
	_, err := q.ExecContext(ctx, `UPDATE playlists SET managed = 1, created_by_spindle = 1 WHERE id = ?`, id)
	return err
}

// TagSnapshot records which plan apply produced a stored snapshot.
func TagSnapshot(ctx context.Context, q execer, playlistID, snapshotID string, planID int64) error {
	_, err := q.ExecContext(ctx, `UPDATE playlist_snapshots SET plan_id = ? WHERE playlist_id = ? AND snapshot_id = ? AND plan_id IS NULL`,
		planID, playlistID, snapshotID)
	return err
}

// StoredItem is one entry of a stored playlist snapshot.
type StoredItem struct {
	Position int    `json:"position"`
	URI      string `json:"uri"`
	TrackID  string `json:"track_id,omitempty"`
	Name     string `json:"name"`
	Artists  string `json:"artists"`
	AddedAt  string `json:"added_at,omitempty"`
	IsLocal  bool   `json:"is_local"`
}

// SnapshotItems returns a stored snapshot's entries in order. Entries
// without a URI (unavailable items) are skipped.
func SnapshotItems(ctx context.Context, q Querier, playlistID, snapshotID string) ([]StoredItem, error) {
	rows, err := q.QueryContext(ctx, `SELECT pi.position, pi.uri, coalesce(pi.track_id, ''), coalesce(t.name, pi.name, ''),
			coalesce(`+TrackArtistsSQL("pi.track_id")+`, ''), coalesce(pi.added_at, ''), pi.is_local
		FROM playlist_items pi LEFT JOIN tracks t ON t.id = pi.track_id
		WHERE pi.playlist_id = ? AND pi.snapshot_id = ? AND pi.uri IS NOT NULL ORDER BY pi.position`, playlistID, snapshotID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StoredItem{}
	for rows.Next() {
		var it StoredItem
		if err := rows.Scan(&it.Position, &it.URI, &it.TrackID, &it.Name, &it.Artists, &it.AddedAt, &it.IsLocal); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// TrackBrief returns a stored track's name and artists; ok is false when
// the track is not stored.
func TrackBrief(ctx context.Context, q Querier, id string) (name, artists string, ok bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT t.name, coalesce(`+TrackArtistsSQL("t.id")+`, '') FROM tracks t WHERE t.id = ?`, id).Scan(&name, &artists)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return name, artists, err == nil, err
}

// PlaylistsNamed returns the user's playlists (still in the library) with
// this name, ignoring case and accents.
func PlaylistsNamed(ctx context.Context, q Querier, name string) ([]PlaylistInfo, error) {
	rows, err := q.QueryContext(ctx, playlistInfoSQL+` WHERE p.removed_at IS NULL AND fold(p.name) = fold(?) ORDER BY p.id`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlaylistInfo
	for rows.Next() {
		p, err := scanPlaylistInfo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Snapshot is one stored version of a playlist.
type Snapshot struct {
	SnapshotID string `json:"snapshot_id"`
	CapturedAt string `json:"captured_at"`
	Source     string `json:"source"`
	Tracks     int    `json:"tracks"`
	PlanID     *int64 `json:"plan_id"`
	Current    bool   `json:"current"`
}

// PlaylistHistory lists a playlist's stored snapshots, newest first.
func PlaylistHistory(ctx context.Context, q Querier, id string, limit int, hint string) (List[Snapshot], error) {
	var total int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM playlist_snapshots WHERE playlist_id = ?`, id).Scan(&total); err != nil {
		return List[Snapshot]{}, err
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT s.snapshot_id, s.captured_at, s.source,
			(SELECT count(*) FROM playlist_items i WHERE i.playlist_id = s.playlist_id AND i.snapshot_id = s.snapshot_id),
			s.plan_id, s.snapshot_id = p.snapshot_id
		FROM playlist_snapshots s JOIN playlists p ON p.id = s.playlist_id
		WHERE s.playlist_id = ? ORDER BY s.captured_at DESC, s.rowid DESC LIMIT ?`, id, limit)
	if err != nil {
		return List[Snapshot]{}, err
	}
	defer rows.Close()
	var out []Snapshot
	for rows.Next() {
		var s Snapshot
		var plan sql.NullInt64
		if err := rows.Scan(&s.SnapshotID, &s.CapturedAt, &s.Source, &s.Tracks, &plan, &s.Current); err != nil {
			return List[Snapshot]{}, err
		}
		if plan.Valid {
			s.PlanID = &plan.Int64
		}
		out = append(out, s)
	}
	return NewList(out, total, hint), rows.Err()
}

// FindSnapshot resolves a snapshot ID, or a unique prefix of at least 6
// characters, among a playlist's stored snapshots.
func FindSnapshot(ctx context.Context, q Querier, playlistID, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if exact, err := lookupString(ctx, q, `SELECT snapshot_id FROM playlist_snapshots WHERE playlist_id = ? AND snapshot_id = ?`, playlistID, ref); err != nil || exact != "" {
		return exact, err
	}
	if len(ref) < 6 {
		return "", &InvalidError{Msg: "give the snapshot ID, or at least 6 characters of it (spindle playlist history <playlist>)"}
	}
	rows, err := q.QueryContext(ctx, `SELECT snapshot_id, captured_at FROM playlist_snapshots WHERE playlist_id = ? AND substr(snapshot_id, 1, length(?2)) = ?2
		ORDER BY captured_at DESC LIMIT ?`, playlistID, ref, maxCandidates)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var cands []Candidate
	for rows.Next() {
		var c Candidate
		if err := rows.Scan(&c.ID, &c.Label); err != nil {
			return "", err
		}
		if c.ID == ref {
			return ref, nil
		}
		c.Label = "captured " + c.Label
		cands = append(cands, c)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	switch len(cands) {
	case 0:
		return "", &NotFoundError{Kind: "snapshot", Query: ref, ByID: true}
	case 1:
		return cands[0].ID, nil
	}
	return "", &AmbiguousError{Kind: "snapshot", Query: ref, Candidates: cands}
}

// Duplicate is a track that appears more than once in a playlist: the same
// track (same URI), or the same song under different releases.
type Duplicate struct {
	PlaylistID string   `json:"playlist_id"`
	Playlist   string   `json:"playlist"`
	Kind       string   `json:"kind"`
	Name       string   `json:"name"`
	Artists    string   `json:"artists"`
	URIs       []string `json:"uris"`
	Positions  []int    `json:"positions"`
}

// Unplaylisted is a liked song in none of the user's playlists.
type Unplaylisted struct {
	TrackID string `json:"track_id"`
	URI     string `json:"uri"`
	Name    string `json:"name"`
	Artists string `json:"artists"`
	SavedAt string `json:"saved_at"`
}

// StalePlaylist is a playlist nothing was added to for a long time, or an
// empty one.
type StalePlaylist struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Tracks    int    `json:"tracks"`
	LastAdded string `json:"last_added"`
	Managed   bool   `json:"managed"`
	Reason    string `json:"reason"`
}

type Audit struct {
	Duplicates   List[Duplicate]     `json:"duplicates"`
	Unplaylisted List[Unplaylisted]  `json:"unplaylisted"`
	Stale        List[StalePlaylist] `json:"stale"`
	StaleDays    int                 `json:"stale_days"`
}

// BuildAudit finds duplicates in the user's playlists, liked songs in no
// playlist, and playlists nothing was added to for staleDays (or empty).
// Each list holds at most limit entries (limit <= 0 for all).
func BuildAudit(ctx context.Context, q Querier, staleDays, limit int, hint string) (*Audit, error) {
	a := &Audit{StaleDays: staleDays}
	cut := func(n int) int {
		if limit > 0 && n > limit {
			return limit
		}
		return n
	}
	rows, err := q.QueryContext(ctx, `SELECT c.playlist_id, c.playlist_name, c.position, c.uri, coalesce(t.name, c.name, ''),
			coalesce(`+TrackArtistsSQL("c.track_id")+`, ''), coalesce((SELECT a.name_key FROM track_artists ta JOIN artists a ON a.id = ta.artist_id
				WHERE ta.track_id = c.track_id ORDER BY ta.position LIMIT 1), '')
		FROM playlist_current c LEFT JOIN tracks t ON t.id = c.track_id
		WHERE c.uri IS NOT NULL ORDER BY fold(c.playlist_name), c.playlist_id, c.position`)
	if err != nil {
		return nil, err
	}
	type entry struct {
		playlist, name, uri, title, artists, artistKey string
		pos                                            int
	}
	var entries []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.playlist, &e.name, &e.pos, &e.uri, &e.title, &e.artists, &e.artistKey); err != nil {
			rows.Close()
			return nil, err
		}
		entries = append(entries, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var dups []Duplicate
	for start := 0; start < len(entries); {
		end := start
		for end < len(entries) && entries[end].playlist == entries[start].playlist {
			end++
		}
		pl := entries[start:end]
		groups := map[string]*Duplicate{}
		var order []string
		for _, e := range pl {
			key, kind := "uri\x00"+e.uri, "same track"
			if e.artistKey != "" && TitleKey(e.title) != "" {
				key, kind = "song\x00"+e.artistKey+"\x00"+TitleKey(e.title), "same song"
			}
			d := groups[key]
			if d == nil {
				d = &Duplicate{PlaylistID: e.playlist, Playlist: e.name, Kind: kind, Name: e.title, Artists: e.artists}
				groups[key] = d
				order = append(order, key)
			}
			d.URIs = append(d.URIs, e.uri)
			d.Positions = append(d.Positions, e.pos)
		}
		for _, k := range order {
			d := groups[k]
			if len(d.URIs) < 2 {
				continue
			}
			if d.Kind == "same song" {
				d.Kind = "same track"
				for _, u := range d.URIs[1:] {
					if u != d.URIs[0] {
						d.Kind = "same song"
					}
				}
			}
			dups = append(dups, *d)
		}
		start = end
	}
	a.Duplicates = NewList(dups[:cut(len(dups))], len(dups), hint)

	var total int
	const orphan = ` FROM saved_tracks s JOIN tracks t ON t.id = s.track_id
		WHERE NOT EXISTS (SELECT 1 FROM playlist_current c WHERE c.track_id = s.track_id)`
	if err := q.QueryRowContext(ctx, `SELECT count(*)`+orphan).Scan(&total); err != nil {
		return nil, err
	}
	lim := limit
	if lim <= 0 {
		lim = -1
	}
	rows, err = q.QueryContext(ctx, `SELECT t.id, t.name, coalesce(`+TrackArtistsSQL("t.id")+`, ''), s.added_at`+orphan+` ORDER BY s.added_at DESC LIMIT ?`, lim)
	if err != nil {
		return nil, err
	}
	var orphans []Unplaylisted
	for rows.Next() {
		var u Unplaylisted
		if err := rows.Scan(&u.TrackID, &u.Name, &u.Artists, &u.SavedAt); err != nil {
			rows.Close()
			return nil, err
		}
		u.URI = "spotify:track:" + u.TrackID
		orphans = append(orphans, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	a.Unplaylisted = NewList(orphans, total, hint)

	cutoff := time.Now().AddDate(0, 0, -staleDays).UTC().Format(time.RFC3339)
	rows, err = q.QueryContext(ctx, `SELECT id, name, n, last, managed FROM (
			SELECT p.id, p.name, p.managed,
				(SELECT count(*) FROM playlist_items i WHERE i.playlist_id = p.id AND i.snapshot_id = p.snapshot_id) AS n,
				coalesce((SELECT max(i.added_at) FROM playlist_items i WHERE i.playlist_id = p.id AND i.snapshot_id = p.snapshot_id), '') AS last
			FROM playlists p WHERE p.removed_at IS NULL AND p.snapshot_id IS NOT NULL)
		WHERE n = 0 OR (last <> '' AND last < ?) ORDER BY n = 0 DESC, last, fold(name)`, cutoff)
	if err != nil {
		return nil, err
	}
	var stale []StalePlaylist
	for rows.Next() {
		var s StalePlaylist
		if err := rows.Scan(&s.ID, &s.Name, &s.Tracks, &s.LastAdded, &s.Managed); err != nil {
			rows.Close()
			return nil, err
		}
		s.Reason = "empty"
		if s.Tracks > 0 {
			s.Reason = fmt.Sprintf("nothing added in %d days", staleDays)
		}
		stale = append(stale, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	a.Stale = NewList(stale[:cut(len(stale))], len(stale), hint)
	return a, nil
}

// MissingItems counts a snapshot's entries Spotify returned without an item
// (unavailable); they hold positions spindle cannot address.
func MissingItems(ctx context.Context, q Querier, playlistID, snapshotID string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM playlist_items WHERE playlist_id = ? AND snapshot_id = ? AND uri IS NULL`, playlistID, snapshotID).Scan(&n)
	return n, err
}

// GetPlanLog returns one plan_log row; NotFoundError when there is none.
func GetPlanLog(ctx context.Context, q Querier, id int64) (*PlanLog, error) {
	l, err := scanPlanLog(q.QueryRowContext(ctx, `SELECT `+planLogCols+` FROM plan_log WHERE id = ?`, id))
	if err == nil && l == nil {
		return nil, &NotFoundError{Kind: "plan", Query: strconv.FormatInt(id, 10), ByID: true}
	}
	return l, err
}

// PlanLogEntry is a plan check or apply, for listing.
type PlanLogEntry struct {
	ID          int64  `json:"id"`
	Action      string `json:"action"`
	Status      string `json:"status"`
	File        string `json:"file"`
	Hash        string `json:"plan_hash"`
	Description string `json:"description"`
	Done        int    `json:"done"`
	Total       int    `json:"total"`
	Error       string `json:"error,omitempty"`
	CreatedAt   string `json:"created_at"`
	FinishedAt  string `json:"finished_at,omitempty"`
	// Resumable is a stopped apply that plan apply on its file resumes: no
	// later check or apply of the same plan replaced it.
	Resumable bool `json:"resumable"`
}

// ListPlanLog lists plan checks and applies, newest first; applyOnly drops
// the checks.
func ListPlanLog(ctx context.Context, q Querier, applyOnly bool, limit int, hint string) (List[PlanLogEntry], error) {
	where := ""
	if applyOnly {
		where = `WHERE action = 'apply'`
	}
	var total int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM plan_log `+where).Scan(&total); err != nil {
		return List[PlanLogEntry]{}, err
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT id, action, status, file, plan_hash, coalesce(json_extract(plan, '$.description'), ''), done, total,
		coalesce(error, ''), created_at, coalesce(finished_at, ''),
		action = 'apply' AND status <> 'ok' AND id = (SELECT max(l.id) FROM plan_log l WHERE l.plan_hash = plan_log.plan_hash)
		FROM plan_log `+where+` ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return List[PlanLogEntry]{}, err
	}
	defer rows.Close()
	out := []PlanLogEntry{}
	for rows.Next() {
		var e PlanLogEntry
		if err := rows.Scan(&e.ID, &e.Action, &e.Status, &e.File, &e.Hash, &e.Description, &e.Done, &e.Total, &e.Error, &e.CreatedAt, &e.FinishedAt, &e.Resumable); err != nil {
			return List[PlanLogEntry]{}, err
		}
		out = append(out, e)
	}
	return NewList(out, total, hint), rows.Err()
}

// ResolvePlaylistExact resolves a playlist by ID, URI, URL or exact name
// (case and accents aside), never by part of a name.
func ResolvePlaylistExact(ctx context.Context, q Querier, ref string) (string, error) {
	return resolve(ctx, q, "playlist", "playlists", ref, func(exact bool) (*sql.Rows, error) {
		if !exact {
			return q.QueryContext(ctx, `SELECT id, name FROM playlists WHERE 0`)
		}
		return q.QueryContext(ctx, `SELECT id, name FROM playlists WHERE removed_at IS NULL AND fold(name) = fold(?) ORDER BY name LIMIT ?`, ref, maxCandidates)
	})
}

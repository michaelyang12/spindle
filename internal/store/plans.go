package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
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
	created := l.CreatedAt
	if created == "" {
		created = Now()
	}
	var finished any
	if l.Status == "ok" {
		finished = created
	}
	res, err := q.ExecContext(ctx, `INSERT INTO plan_log (action, plan_hash, plan, file, status, state, done, total, error, created_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, l.Action, l.Hash, l.Plan, l.File, l.Status, l.State, l.Done, l.Total, nullString(l.Error), created, finished)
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

// CheckRetention is how long a plan check that was never applied is kept.
const CheckRetention = 30 * 24 * time.Hour

// SetPlanLogErrorCode records the contract error code a stopped apply
// stopped with.
func SetPlanLogErrorCode(ctx context.Context, q execer, id int64, code string) error {
	_, err := q.ExecContext(ctx, `UPDATE plan_log SET error_code = ? WHERE id = ?`, code, id)
	return err
}

// AllPlanLog returns every check and apply, newest first, with its error
// code ("" when none was recorded).
func AllPlanLog(ctx context.Context, q Querier) ([]PlanLog, []string, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+planLogCols+`, coalesce(error_code, '') FROM plan_log ORDER BY id DESC`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []PlanLog
	var codes []string
	for rows.Next() {
		var l PlanLog
		var code string
		if err := rows.Scan(&l.ID, &l.Action, &l.Hash, &l.Plan, &l.File, &l.Status, &l.State, &l.Done, &l.Total, &l.Error, &l.CreatedAt, &l.FinishedAt, &code); err != nil {
			return nil, nil, err
		}
		out, codes = append(out, l), append(codes, code)
	}
	return out, codes, rows.Err()
}

// PruneChecks deletes plan checks no apply ran that are older than
// CheckRetention. A check an apply ran is kept as long as the apply (plan
// apply --check-id replays it); applies are kept: they record what spindle
// changed, and undo restores from them.
func PruneChecks(ctx context.Context, q execer) error {
	cutoff := time.Now().Add(-CheckRetention).UTC().Format(time.RFC3339)
	_, err := q.ExecContext(ctx, `DELETE FROM plan_log WHERE action = 'check' AND created_at < ? AND NOT EXISTS (
		SELECT 1 FROM plan_log a WHERE a.action = 'apply' AND a.plan_hash = plan_log.plan_hash
		AND json_extract(a.state, '$.check_id') = plan_log.id)`, cutoff)
	return err
}

// PlanLogByID returns a check or apply by ID, or nil.
func PlanLogByID(ctx context.Context, q Querier, id int64) (*PlanLog, error) {
	return scanPlanLog(q.QueryRowContext(ctx, `SELECT `+planLogCols+` FROM plan_log WHERE id = ?`, id))
}

// AppliesOf returns the applies of a plan made after the row after,
// newest first.
func AppliesOf(ctx context.Context, q Querier, hash string, after int64) ([]PlanLog, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+planLogCols+` FROM plan_log WHERE action = 'apply' AND plan_hash = ? AND id > ? ORDER BY id DESC`, hash, after)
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

// SetPlanLogResult stores a finished apply's result document data.
func SetPlanLogResult(ctx context.Context, q execer, id int64, result []byte) error {
	_, err := q.ExecContext(ctx, `UPDATE plan_log SET result = ? WHERE id = ?`, string(result), id)
	return err
}

// PlanLogResult is the stored result of an apply, or nil.
func PlanLogResult(ctx context.Context, q Querier, id int64) ([]byte, error) {
	var r sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT result FROM plan_log WHERE id = ?`, id).Scan(&r); err != nil {
		return nil, err
	}
	if !r.Valid {
		return nil, nil
	}
	return []byte(r.String), nil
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
	LastAdded        string `json:"last_added,omitempty"`
	FetchedAt        string `json:"fetched_at,omitempty"`
	RemovedAt        string `json:"removed_at,omitempty"`
}

const playlistInfoSQL = `SELECT p.id, p.name, p.description, p.public, p.collaborative, p.managed, p.created_by_spindle,
		coalesce(p.snapshot_id, ''),
		(SELECT count(*) FROM playlist_items i WHERE i.playlist_id = p.id),
		coalesce((SELECT max(i.added_at) FROM playlist_items i WHERE i.playlist_id = p.id), ''),
		coalesce(p.fetched_at, ''), coalesce(p.removed_at, '')
	FROM playlists p`

func scanPlaylistInfo(row interface{ Scan(...any) error }) (PlaylistInfo, error) {
	var p PlaylistInfo
	var public sql.NullInt64
	err := row.Scan(&p.ID, &p.Name, &p.Description, &public, &p.Collaborative, &p.Managed, &p.CreatedBySpindle,
		&p.SnapshotID, &p.Tracks, &p.LastAdded, &p.FetchedAt, &p.RemovedAt)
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

// SetManaged opts the playlists prepare resolves in to (managed) or out of
// plan changes, in one transaction with the resolution: all or none.
// changed[i] is false when the i-th playlist already was in that state. A
// playlist needs stored items before it can be managed.
func SetManaged(ctx context.Context, db *DB, managed bool, prepare func(q Querier) ([]string, error)) (changed []bool, err error) {
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		ids, err := prepare(tx)
		if err != nil {
			return err
		}
		out := make([]bool, len(ids))
		for i, id := range ids {
			p, err := GetPlaylistInfo(ctx, tx, id)
			if err != nil {
				return err
			}
			if managed && p.SnapshotID == "" {
				return fmt.Errorf("playlist %s has no stored items yet; run spindle sync --only playlists first", p.Name)
			}
			if p.Managed == managed {
				continue
			}
			out[i] = true
			if _, err := tx.ExecContext(ctx, `UPDATE playlists SET managed = ? WHERE id = ?`, boolInt(managed), id); err != nil {
				return err
			}
		}
		changed = out
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

// MarkCreated flags a playlist spindle created; such playlists are managed.
func MarkCreated(ctx context.Context, q execer, id string) error {
	_, err := q.ExecContext(ctx, `UPDATE playlists SET managed = 1, created_by_spindle = 1 WHERE id = ?`, id)
	return err
}

// StoredItem is one entry of a playlist's stored contents.
type StoredItem struct {
	Position int    `json:"position"`
	URI      string `json:"uri"`
	TrackID  string `json:"track_id,omitempty"`
	Name     string `json:"name"`
	Artists  string `json:"artists"`
	AddedAt  string `json:"added_at,omitempty"`
	IsLocal  bool   `json:"is_local"`
}

// PlaylistItems returns a playlist's stored entries in order. Entries
// without a URI (unavailable items) are skipped.
func PlaylistItems(ctx context.Context, q Querier, playlistID string) ([]StoredItem, error) {
	rows, err := q.QueryContext(ctx, `SELECT pi.position, pi.uri, coalesce(pi.track_id, ''), coalesce(t.name, pi.name, ''),
			coalesce(`+TrackArtistsSQL("pi.track_id")+`, ''), coalesce(pi.added_at, ''), pi.is_local
		FROM playlist_items pi LEFT JOIN tracks t ON t.id = pi.track_id
		WHERE pi.playlist_id = ? AND pi.uri IS NOT NULL ORDER BY pi.position`, playlistID)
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

// PlaylistsNamed returns the user's playlists (still in the library) whose
// name has the same match key (docs/contract/matching.md): case, accents
// and punctuation ignored.
func PlaylistsNamed(ctx context.Context, q Querier, name string) ([]PlaylistInfo, error) {
	rows, err := q.QueryContext(ctx, playlistInfoSQL+` WHERE p.removed_at IS NULL AND p.match_key = match_key(?) ORDER BY p.id`, name)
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

// MissingItems counts a playlist's stored entries Spotify returned without
// an item (unavailable); they hold positions spindle cannot address.
func MissingItems(ctx context.Context, q Querier, playlistID string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM playlist_items WHERE playlist_id = ? AND uri IS NULL`, playlistID).Scan(&n)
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

// ResolvePlaylistExact resolves a playlist by ID, URI, URL or name. Under
// the acceptance rule only an exact (or ID) match resolves, as ResolvePlaylist.
func ResolvePlaylistExact(ctx context.Context, q Querier, ref string) (string, error) {
	return ResolvePlaylist(ctx, q, ref)
}
